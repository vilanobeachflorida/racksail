package migration

import (
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"

	// The sources the module comes with register themselves.
	_ "github.com/vilanobeachflorida/racksail/modules/migration/cpanel"
	_ "github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	_ "github.com/vilanobeachflorida/racksail/modules/migration/directadmin"
	_ "github.com/vilanobeachflorida/racksail/modules/migration/generic"
	_ "github.com/vilanobeachflorida/racksail/modules/migration/hestia"
	_ "github.com/vilanobeachflorida/racksail/modules/migration/plesk"
	_ "github.com/vilanobeachflorida/racksail/modules/migration/unraid"
)

//go:embed manifest.yaml
var manifest []byte

// ID is the module's id.
const ID = "migration"

// Module is the migration module.
type Module struct {
	modules.Base

	svc atomic.Pointer[modules.Services]
	// resolve finds the addresses of sources' names; tests replace it.
	resolve remote.Resolver
	// dial connects to a source's API at the address the dialer checked;
	// tests replace it.
	dial source.Dialer

	mu       sync.Mutex
	fqdn     string
	handled  map[jobs.Queue]bool
	approved func()
	// following stops following applied change sets.
	following func()
	// uploading serializes the pieces uploaded to each migration.
	uploading map[store.ID]*sync.Mutex
}

func init() {
	modules.Register(New())
}

// New returns the module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), resolve: remote.SystemResolver}
}

// services returns the panel's services, or nil before the panel gave them.
func (m *Module) services() *modules.Services { return m.svc.Load() }

// bind keeps the services for work that runs before Start, such as the
// hooks and capabilities the panel builds when it starts.
func (m *Module) bind(svc *modules.Services) {
	if svc != nil && m.svc.Load() == nil {
		m.svc.Store(svc)
	}
}

func (m *Module) log() *slog.Logger {
	if svc := m.services(); svc != nil && svc.Log != nil {
		return svc.Log
	}
	return slog.Default()
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return []store.Kind{Migration} }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	r := &reconciler{m: m}
	return []reconcile.Reconciler{merging{Reconciler: reconcile.Typed(Migration, r), r: r}}
}

// Capabilities implements modules.CapabilityProvider: what migrations run
// is watched like everything else, and what they made starts once its data
// is there.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.bind(svc)
	return []capabilities.Provision{capabilities.Monitoring.Provide(monitoring{m: m}), capabilities.Restores.Provide(waiting{})}
}

// Start implements modules.Starter: the module's jobs, the names of sites'
// previews for the edge's certificates, and the imports applied from
// their previews.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.svc.Store(svc)
	if svc.Agent != nil {
		if facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil {
			m.mu.Lock()
			m.fqdn = facts.FQDN
			if m.fqdn == "" {
				m.fqdn = facts.Hostname
			}
			m.mu.Unlock()
		}
	}
	m.mu.Lock()
	if m.approved == nil {
		m.approved = edge.DefaultAnswers.ApproveNames(m.approveName)
	}
	if m.following == nil && svc.Events != nil {
		m.following = m.followApplied(svc.Events)
	}
	m.mu.Unlock()
	return m.handleJobs(svc)
}

// Stop implements modules.Stopper.
func (m *Module) Stop(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.approved != nil {
		m.approved()
		m.approved = nil
	}
	if m.following != nil {
		m.following()
		m.following = nil
	}
	return nil
}

// serverName is the server's name, under which previews get names.
func (m *Module) serverName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fqdn
}

// approveName lets the edge obtain a certificate for any of the names of
// a site's preview, its aliases' included.
func (m *Module) approveName(ctx context.Context, name string) (bool, error) {
	svc := m.services()
	if svc == nil {
		return false, nil
	}
	same := func(h string) bool { return strings.EqualFold(h, name) }
	found := false
	err := eachMigration(ctx, svc.Store, func(mig *store.Object[MigrationSpec, MigrationStatus]) {
		for _, p := range mig.Status.Previews {
			if same(strings.TrimPrefix(p.URL, "https://")) || slices.ContainsFunc(p.Hosts, same) {
				found = true
			}
		}
	})
	return found, err
}

// eachMigration visits every migration.
func eachMigration(ctx context.Context, rd store.Reader, fn func(*store.Object[MigrationSpec, MigrationStatus])) error {
	cursor := ""
	for {
		list, next, err := Migration.List(ctx, rd, store.Query{Kind: KindMigration, Cursor: cursor, Limit: store.MaxLimit})
		if err != nil {
			return err
		}
		for _, mig := range list {
			fn(mig)
		}
		if next == "" {
			return nil
		}
		cursor = next
	}
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type { return eventTypes() }

// HealthChecks implements modules.HealthProvider: migrations whose last
// job failed.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{
		Name: "migrations",
		Check: func(ctx context.Context, svc *modules.Services) error {
			var failed []string
			err := eachMigration(ctx, svc.Store, func(mig *store.Object[MigrationSpec, MigrationStatus]) {
				if mig.Status.Phase == store.PhaseFailed || mig.Status.Failed != "" {
					failed = append(failed, mig.Spec.Name)
				}
			})
			if err != nil {
				return err
			}
			if len(failed) > 0 {
				return errors.New("migrations failing: " + strings.Join(failed, ", "))
			}
			return nil
		},
	}}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: KindMigration, Description: "A move from another server: a CWP or Plesk server read over SSH, any SSH server mapped by hand, or another source the sources list names. " +
			"Create one with the source's address, user, password or key and the host key fingerprint the person gives, which they read in the " +
			"panel's form and check with the server's owner; " +
			"then scan, adjust the selection, copy the data, import, check the previews, switch and finish.",
			Examples: []string{"Migrate everything from my old CWP server at old.example.net", "Which accounts on the old server can't come over as they are?"}},
		{Kind: KindMigration, Action: ActionScan, Description: "Reads the source again, changing nothing there, and remakes the plan with its warnings.",
			Examples: []string{"Scan the old server again"}},
		{Kind: KindMigration, Action: ActionSync, Description: "Copies the chosen sites, databases and mail into the staging directory; running it again only copies what changed.",
			Examples: []string{"Copy the data from the old server", "Copy again what changed since yesterday"}},
		{Kind: KindMigration, Action: ActionPrepareCutover, Description: "Lowers the TTLs of the domains' records in the old server's zones when the migration may change them, " +
			"and lists the domains whose TTLs to lower where their DNS is hosted otherwise. Run it a day or so before the switch.",
			Examples: []string{"Prepare the switch of example.com"}},
		{Kind: KindMigration, Action: ActionCutover, Description: "Copies what changed one last time, points the old server's zones at this server when the migration may change them, " +
			"and lists the name servers and records to set where each domain's DNS is hosted. High risk: visitors and mail go to this server from then on.",
			Examples: []string{"Switch the migrated sites to this server"}},
		{Kind: KindMigration, Action: ActionCatchUp, Description: "Brings mail that still arrived on the old server after the switch.",
			Examples: []string{"Catch up the mail from the old server"}},
		{Kind: KindMigration, Action: ActionFinish, Description: "Ends the migration: previews go and the staging copies are deleted, while everything imported stays.",
			Examples: []string{"Finish the migration"}},
		{Kind: KindMigration, Action: ActionRollback, Description: "Undoes the migration's imports and puts the old server's zones back. Destructive: what was imported is removed.",
			Examples: []string{"Roll back the migration from the old CWP server"}},
	}
}
