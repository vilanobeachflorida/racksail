package monitoring

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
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

// The module counts the sign-ins that fail while it is on.
func TestFailedSignInsCountWhileOn(t *testing.T) {
	te := newTestEnv(t)
	te.m.background = true
	ctx := t.Context()
	failed := func() int {
		t.Helper()
		if err := te.Services.Audit.Record(ctx, events.AuditRecord{Action: events.SignInAction, Outcome: events.OutcomeFailed}); err != nil {
			t.Fatal(err)
		}
		n, _ := te.m.warnings.signIns.of(te.clock())
		return n
	}
	if err := te.m.Start(ctx, te.Services); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); failed() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("sign-ins that fail don't count")
		}
	}
	if err := te.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if before, after := failed(), failed(); before != after {
		t.Errorf("sign-ins that fail count while the module is off: %d, then %d", before, after)
	}
}

// The module's tables are the panel's: when a process starts a panel
// again, as the command's tests do with the module the binary registers,
// the module reads and writes the new panel's database, not the one closed
// with the panel before.
func TestTablesFollowThePanel(t *testing.T) {
	ctx := context.Background()
	m := New()
	m.dir = t.TempDir()
	open := func() (*store.DB, *modules.Services) {
		t.Helper()
		db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if err := db.Migrate(ctx, m.Manifest().ID, m.Migrations()); err != nil {
			t.Fatal(err)
		}
		st, err := store.NewSQLite(ctx, db, store.NewKindRegistry())
		if err != nil {
			t.Fatal(err)
		}
		return db, &modules.Services{Store: st}
	}
	before, svc := open()
	m.bind(svc)
	if _, err := m.store(ctx); err != nil {
		t.Fatal(err)
	}
	before.Close()
	_, svc = open()
	m.bind(svc)
	ds, err := m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ds.metrics.Names(ctx, ""); err != nil {
		t.Errorf("reading the metrics of the panel started again: %v", err)
	}
}
