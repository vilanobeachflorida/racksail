package web

import (
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the web hosting module.
type Module struct {
	modules.Base

	mu       sync.RWMutex
	services *modules.Services
	// fqdn and address are the server's name and address, for temporary
	// names, which Start reads from the machine.
	fqdn, address string

	// checker verifies domains; tests replace it.
	checker domainChecker
	// verifyNow holds what checking a site's domains on request found,
	// until its reconcile records it.
	verifyNow sync.Map
	// restarts holds the sites on a runtime that moved to a new patch
	// release, until the runtime's status saying so is stored.
	restarts sync.Map

	// certificates wakes followCertificates when what an uploaded
	// certificate installed changes.
	certificates chan struct{}

	stop    context.CancelFunc
	done    chan struct{}
	removed func()
	running atomic.Bool
}

func init() {
	modules.Register(New())
}

// New returns the module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), checker: netChecker{}, certificates: make(chan struct{}, 1)}
}

// servicesT is the services the module works with.
type servicesT = modules.Services

func (m *Module) setServices(svc *modules.Services) {
	if svc == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.services = svc
}

// svc returns the panel's services, once the panel gave them.
func (m *Module) svc() *modules.Services {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.services
}

// caps returns what modules provide each other.
func (m *Module) caps() *capabilities.Registry {
	if svc := m.svc(); svc != nil {
		return svc.Capabilities
	}
	return nil
}

// edge returns the router of the edge, when the panel has one.
func (m *Module) edge() edge.Router {
	if svc := m.svc(); svc != nil {
		return svc.Edge
	}
	return nil
}

// edgeOf returns the router of the edge that serves what runs on server:
// the panel's own, or a joined server's through the cluster.
func (m *Module) edgeOf(ctx context.Context, server store.ID) (edge.Router, error) {
	return capabilities.EdgeOf(ctx, m.caps(), m.edge(), server)
}

// agentOf returns the agent of the server something runs on: the panel's
// own, or a joined server's through the cluster.
func (m *Module) agentOf(ctx context.Context, svc *modules.Services, server store.ID) (agent.Client, error) {
	return capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, server)
}

func (m *Module) log() *slog.Logger {
	if svc := m.svc(); svc != nil && svc.Log != nil {
		return svc.Log
	}
	return slog.Default()
}

// serverName returns the server's name and address, for temporary names.
func (m *Module) serverName() (string, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fqdn, m.address
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind {
	return []store.Kind{Site, Runtime, Preview, Certificate}
}

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	sites := &siteReconciler{m: m}
	return []reconcile.Reconciler{
		sites,
		&runtimeReconciler{m: m},
		&previewReconciler{site: sites},
		&certificateReconciler{m: m},
	}
}

// Capabilities implements modules.CapabilityProvider.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.setServices(svc)
	return []capabilities.Provision{
		capabilities.Monitoring.Provide(monitoringTargets{m: m}),
		capabilities.Usage.Provide(usageReporter{}),
		capabilities.Archive.Provide(accountArchive{m: m}),
		capabilities.DNSNames.Provide(dnsNames{m: m}),
		capabilities.SiteReleases.Provide(siteReleases{m: m}),
	}
}

// Backups implements modules.BackupProvider.
func (m *Module) Backups() []modules.Backup { return m.backups() }

// Events implements modules.EventProvider: what happens to sites besides
// the generated events of their kinds and actions.
func (m *Module) Events() []events.Type { return eventTypes() }

// HealthChecks implements modules.HealthProvider: sites that fail are
// what the module's health report says.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{
		Name: "sites",
		Check: func(ctx context.Context, svc *modules.Services) error {
			var failed []string
			err := eachSite(ctx, svc.Store, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) {
				if s.Status.Phase == store.PhaseFailed {
					failed = append(failed, s.Spec.Name)
				}
			})
			if err != nil {
				return err
			}
			if len(failed) > 0 {
				return errors.New("sites failing: " + strings.Join(failed, ", "))
			}
			return nil
		},
	}, {
		Name: "runtimes",
		Check: func(ctx context.Context, svc *modules.Services) error {
			list, _, err := Runtime.List(ctx, svc.Store, store.Query{Kind: Runtime.Name(), Limit: store.MaxLimit})
			if err != nil {
				return err
			}
			var failed []string
			for _, rt := range list {
				if rt.Status.Phase == store.PhaseFailed {
					failed = append(failed, rt.Spec.Ref)
				}
			}
			if len(failed) > 0 {
				return errors.New("runtimes failing to install: " + strings.Join(failed, ", "))
			}
			return nil
		},
	}}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Site.Name(), Description: "A site or app. Its stack decides what runs it; a framework preset fills in builds, processes and jobs. Change domains, rules and settings with an update; deploy, roll back and restart with actions.",
			Examples: []string{"Create a WordPress site for example.com", "Add www.example.org to my blog", "Turn on the page cache for example.com", "Put shop.example.com in maintenance mode"}},
		{Kind: Site.Name(), Action: actionDeploy, Description: "Builds and releases the site from Git, an upload, or another site of the account; undo rolls back.",
			Examples: []string{"Deploy the main branch of my-app", "Deploy my staging site to production"}},
		{Kind: Site.Name(), Action: actionRollback, Description: "Makes an earlier release live again. The site's status lists the releases kept.",
			Examples: []string{"Roll example.com back to the release before"}},
		{Kind: Site.Name(), Action: actionRun, Description: "Runs WP-CLI, Composer, npm, artisan and the like in the site's sandbox and shows what they printed.",
			Examples: []string{"List the plugins of my WordPress site", "Run composer install on my Laravel site"}},
		{Kind: Site.Name(), Action: actionPush, Description: "Copies a staging site's files, database or both to its production site, after a snapshot of production.",
			Examples: []string{"Push staging to production, files only"}},
		{Kind: Runtime.Name(), Description: "Runtimes install themselves the first time a site needs them and go when none does, unless a runtime item from the catalog installed them, which keeps them while it is installed; patch releases follow automatically."},
	}
}

// InboxSources implements modules.InboxProvider: sites on runtimes past
// their end of life, sites whose domains don't point here yet, and
// releases that failed to build.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	return []inbox.Registration{{Name: "web", Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
		return m.inboxItems(ctx, svc)
	})}}
}

// Start implements modules.Starter: it learns the server's name, answers
// the edge's questions about sites' names, removes previews that expired,
// keeps sites' records with the addresses they are reached at and has
// sites take up and let go of uploaded certificates on time.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.setServices(svc)
	if !m.running.CompareAndSwap(false, true) {
		return nil
	}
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
	m.removed = edge.DefaultAnswers.ApproveNames(m.approveName)
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.stop, m.done = cancel, make(chan struct{})
	go m.housekeeping(runCtx, subscribeAddresses(svc))
	return nil
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error {
	if !m.running.CompareAndSwap(true, false) {
		return nil
	}
	if m.removed != nil {
		m.removed()
	}
	m.stop()
	select {
	case <-m.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// housekeepingEvery is how often expired previews are looked for.
const housekeepingEvery = time.Hour

// housekeeping removes previews nobody pushed to for a while, and keeps
// sites following the addresses they are reached at and the times their
// uploaded certificates start and stop being valid.
func (m *Module) housekeeping(ctx context.Context, assigned *events.Subscription) {
	defer close(m.done)
	var followers sync.WaitGroup
	followers.Go(func() { m.followAddresses(ctx, assigned) })
	followers.Go(func() {
		m.followCertificates(ctx, func(id store.ID, reason string) {
			if svc := m.svc(); svc != nil && svc.Modules != nil {
				svc.Modules.Enqueue(id, reason)
			}
		})
	})
	defer followers.Wait()
	ticker := time.NewTicker(housekeepingEvery)
	defer ticker.Stop()
	for {
		if err := m.expirePreviews(ctx, time.Now()); err != nil && ctx.Err() == nil {
			m.log().Warn("removing expired previews", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// expirePreviews removes the previews whose last push is older than their
// site allows.
func (m *Module) expirePreviews(ctx context.Context, now time.Time) error {
	svc := m.svc()
	if svc == nil || svc.Pipeline == nil {
		return nil
	}
	previews, _, err := Preview.List(ctx, svc.Store, store.Query{Kind: Preview.Name(), Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, p := range previews {
		if p.Deleted() {
			continue
		}
		site, err := Site.Get(ctx, svc.Store, p.Spec.Site)
		days := 14
		if err == nil && site.Spec.Previews.ExpireDays > 0 {
			days = site.Spec.Previews.ExpireDays
		}
		last := p.CreatedAt
		if p.Status.Deployed != nil {
			last = *p.Status.Deployed
		}
		if now.Sub(last) < time.Duration(days)*24*time.Hour {
			continue
		}
		actor := &auth.Actor{Type: auth.ActorSystem, Name: "web hosting", Source: auth.SourceSystem,
			Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
		if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: actor, Title: "Remove the expired preview of " + p.Spec.Branch,
			Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Preview.Name(), ID: p.ID}}}); err != nil {
			return err
		}
		m.publish(ctx, eventPreviewExpired, events.Event{Subject: p.ID, Kind: Preview.Name(), Scope: p.Scope, Actor: actor,
			Message: "The preview of " + p.Spec.Branch + " had no push for " + strconv.Itoa(days) + " days and was removed."},
			PreviewExpired{Site: p.Spec.Site, Branch: p.Spec.Branch, Days: days})
	}
	return nil
}

// approveName tells the edge whether a name may get a certificate on
// demand: a site's or a preview's. Of the server's own names, only a
// site's own temporary address is one.
func (m *Module) approveName(ctx context.Context, name string) (bool, error) {
	svc := m.svc()
	if svc == nil {
		return false, nil
	}
	name = strings.ToLower(name)
	own := m.reserved()
	found := false
	err := eachSite(ctx, svc.Store, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) {
		if s.Spec.Suspended == nil && containsHost(s.Status.Hosts, name) && (!reservedName(name, own) || tempHost(s.Status) == name) {
			found = true
		}
	})
	if err != nil || found {
		return found, err
	}
	previews, _, err := Preview.List(ctx, svc.Store, store.Query{Kind: Preview.Name(), Limit: store.MaxLimit})
	if err != nil {
		return false, err
	}
	for _, p := range previews {
		if p.Status.URL == "https://"+name {
			return true, nil
		}
	}
	return false, nil
}

func containsHost(hosts []string, name string) bool {
	for _, h := range hosts {
		if strings.EqualFold(h, name) {
			return true
		}
	}
	return false
}
