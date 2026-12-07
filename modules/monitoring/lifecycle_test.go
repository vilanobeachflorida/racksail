package monitoring

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Turning the module on installs nothing and changes nothing on the
// server; its settings write the journals' retention, for the server and
// every account's namespace, and a check and an alert rule are kept in the
// panel; removing the module takes the journals back to their own settings
// and leaves nothing behind.
func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	m := New()
	m.background = false
	m.dir = t.TempDir()
	var slug string
	modulestest.Lifecycle(t, m, modulestest.Use{
		Setup: func(t *testing.T, e *modulestest.Env) {
			scope := e.Account(t)
			acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
			if err != nil {
				t.Fatal(err)
			}
			slug = acct.Spec.Slug
		},
		Changes: func(e *modulestest.Env) []changeset.Change {
			server := store.ServerScope()
			return []changeset.Change{
				{Op: changeset.OpCreate, Kind: Settings.Name(), Scope: server, Spec: modulestest.JSON(t, SettingsSpec{
					Logs: LogSettings{Journals: true, SystemDays: 60, AccountMaxMB: 128},
				})},
				{Op: changeset.OpCreate, Kind: Check.Name(), Scope: server, Spec: modulestest.JSON(t, CheckSpec{
					Name: "Agent", Type: CheckUnit, Target: "racksail-agent.service",
				})},
				{Op: changeset.OpCreate, Kind: AlertRule.Name(), Scope: server, Spec: modulestest.JSON(t, AlertRuleSpec{
					Name: "Disk almost full", Condition: AlertCondition{Type: CondMetric, Metric: MetricFSPercent, Target: "/", Threshold: 90},
				})},
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			files := e.Machine.Backend().Files
			sys, err := files.ReadFile(ctx, journaldDropIn, maxJournalConfig)
			if err != nil || !strings.Contains(string(sys), "MaxRetentionSec=60day") {
				t.Errorf("the system journal's settings = %q, %v", sys, err)
			}
			acct, err := files.ReadFile(ctx, namespaceConfig(slug), maxJournalConfig)
			if err != nil || !strings.Contains(string(acct), "SystemMaxUse=128M") {
				t.Errorf("the account's journal settings = %q, %v", acct, err)
			}
		},
	},
		modulestest.StandIn("web", capabilities.Monitoring.Provide(capabilitiestest.NewMonitoring())),
		modulestest.StandIn("hosting", capabilities.Plans.Provide(capabilitiestest.NewPlans())),
	)
}

// The module stops cleanly however soon after it started, even before its
// background work has begun, as the panel stopping at once does.
func TestStopRightAfterStart(t *testing.T) {
	te := newTestEnv(t)
	te.m.background = true
	ctx := context.Background()
	for range 300 {
		if err := te.m.Start(ctx, te.Services); err != nil {
			t.Fatal(err)
		}
		if err := te.m.Stop(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if te.m.running() {
		t.Error("the module's background work runs after it stopped")
	}
}
