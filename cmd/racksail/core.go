package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing/publishingapi"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/events/webhook"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/hooks/rules"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/logspace"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/ownca"
	"github.com/vilanobeachflorida/racksail/internal/power"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/webui"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

// core is what the panel runs: the store, the change pipeline and
// everything modules work with.
type core struct {
	log      *slog.Logger
	agent    agent.Client
	modules  *modules.Registry
	manager  *modules.Manager
	services *modules.Services
	health   []api.HealthCheck
	db       *store.DB
	timeline *events.Log
	webhooks *webhook.Dispatcher
	queue    *jobs.Manager
	runner   *reconcile.Runner
	inbox    *inbox.Service
	// answers keeps what keyed requests outside the change pipeline
	// answered, so a retry gets the first answer.
	answers api.Answers
	// themes keeps the files of the themes' packages.
	themes *themes.Service
	// identity signs people in; owners says whose each account is.
	identity *identity.Service
	owners   *account.Ownership
	// hosts are the other names the panel is served under, such as
	// resellers' own.
	hosts auth.PanelHosts
	// front is how the panel is served to browsers, nil in development.
	front *panelHosts
	// publishing is what the panel does with the edge for modules, and
	// answers the edge about requests to what it publishes.
	publishing *publishing.Service
	// visitors knows whether people on the internet can open the panel.
	visitors *visitors
	// consoleRequests follows how the panel answers what the server's
	// console asks of it.
	consoleRequests installer.RequestStats
	// base is the background work's context, which cancel ends; work
	// counts the work, so stop can wait for it before closing the
	// database.
	base   context.Context
	cancel context.CancelFunc
	work   sync.WaitGroup
}

// outside is how the panel reaches what catalogs' recipes name, their
// downloads and the sites they set up: over the network where a client is
// nil.
type outside struct {
	// downloads checks what recipes download.
	downloads *http.Client
	// visits makes the requests of their HTTP health checks.
	visits *http.Client
	// domains are those the server's network looks names up in, the
	// machine's when nil.
	domains func() []string
}

// newCore wires the panel's services around an agent client and an edge
// router. Resources, change sets, jobs, the timeline, the audit log and
// webhook deliveries are kept in the panel database. sockets are the ones
// systemd passed in: whether the edge has one says where it reaches the
// panel, and the add-ons' one is where they call it.
// onStick says that the server runs from a USB stick rather than from a
// system disk. It stays so for as long as the panel runs, so nothing asks
// the agent for it.
func newCore(ctx context.Context, cfg config.Config, log *slog.Logger, agentClient agent.Client, router edge.Router, sockets passedSockets, reach outside, onStick bool) (c *core, err error) {
	if err := checkRegistries(); err != nil {
		return nil, err
	}
	hooksAllowed, err := cfg.Webhooks.AllowedNetworks()
	if err != nil {
		return nil, err
	}
	db, err := store.OpenDB(ctx, cfg.Paths.Database())
	if err != nil {
		return nil, err
	}
	// The background work lives until stop ends it, whether or not the
	// command's context ends first.
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		if err != nil {
			cancel()
			db.Close()
		}
	}()
	kinds := store.Kinds()
	st, err := store.NewSQLite(ctx, db, kinds)
	if err != nil {
		return nil, err
	}
	reg := modules.Default()
	// Modules' tables are brought up to date before anything reads them.
	for _, m := range reg.All() {
		if mp, ok := m.(modules.MigrationProvider); ok {
			if err := db.Migrate(ctx, m.Manifest().ID, mp.Migrations()); err != nil {
				return nil, fmt.Errorf("module %s: %w", m.Manifest().ID, err)
			}
		}
	}
	keep := cfg.Retention
	timeline, err := events.NewSQL(ctx, db, events.Options{
		Retention: events.Retention{Events: time.Duration(keep.Events), Audit: time.Duration(keep.Audit)}, Log: log,
	})
	if err != nil {
		return nil, err
	}
	fromBackup, firstSince := stateFromBackup(cfg.Paths.State)
	queue, err := jobs.NewSQL(ctx, db, jobs.ManagerOptions{Workers: 4, Retention: jobs.Retention{Finished: time.Duration(keep.Jobs)}, Elsewhere: firstSince, Log: log})
	if err != nil {
		return nil, err
	}
	changeSets, err := changeset.NewSQLStorage(ctx, db)
	if err != nil {
		return nil, err
	}
	people, err := identity.NewSQL(ctx, db)
	if err != nil {
		return nil, err
	}

	hookReg := hooks.NewRegistry()
	if err := modules.DeclareHookPoints(hookReg, reg, kinds); err != nil {
		return nil, err
	}
	// A hook the circuit breaker switched off stays off across restarts,
	// until an admin switches it back on.
	breakers, err := hooks.NewSQLBreakers(ctx, db)
	if err != nil {
		return nil, err
	}
	if err := hookReg.UseBreakerStore(ctx, breakers, log); err != nil {
		return nil, err
	}

	facts := func(ctx context.Context) (system.MachineFacts, error) {
		return agent.GetFacts.Call(ctx, agentClient, agent.Empty{}, agent.CallOptions{})
	}
	vault, err := openSecrets(ctx, cfg, log, agentClient)
	if err != nil {
		return nil, err
	}
	recs := reconcile.NewRegistry()
	runner := &reconcile.Runner{
		Store: st, Agent: agentClient, Registry: recs, Secrets: vault, Events: timeline, Log: log,
		Facts: func(ctx context.Context, server store.ID) (system.MachineFacts, error) { return facts(ctx) },
	}
	// The services are filled in as their parts are built; the module
	// manager holds them from the start.
	svc := &modules.Services{
		Config: cfg, Store: st, Kinds: kinds, Jobs: queue, Events: timeline, Audit: timeline,
		Agent: agentClient, Edge: router, Secrets: vault, Log: log,
	}
	manager := modules.NewManager(reg, modules.ManagerOptions{Facts: facts, Services: svc, Enqueue: runner.Enqueue, LookAgain: runner.LookAgain, Idle: runner.Idle, Unplace: runner.Unplace, Log: log})
	svc.Modules = manager
	// What modules provide each other is available while the module that
	// provides it is on; they provide it once every service is built.
	svc.Capabilities = modules.NewCapabilities(manager)
	// Resources placed on other servers of a cluster reconcile through
	// those servers' agents, which the cluster module reaches.
	runner.Agents = func(ctx context.Context, server store.ID) (agent.Client, error) {
		servers, err := capabilities.Servers.Get(svc.Capabilities)
		if err != nil {
			return nil, err
		}
		return servers.Agent(ctx, server)
	}
	runner.Facts = func(ctx context.Context, server store.ID) (system.MachineFacts, error) {
		if server == "" {
			return facts(ctx)
		}
		client, err := runner.AgentFor(ctx, server)
		if err != nil {
			return system.MachineFacts{}, err
		}
		return agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	}
	if err := recs.Register(manager.Reconciler()); err != nil {
		return nil, err
	}
	// The reconcilers of a module that is off leave the server alone.
	for _, m := range reg.All() {
		if rp, ok := m.(modules.ReconcilerProvider); ok {
			for _, r := range rp.Reconcilers() {
				if err := recs.Register(manager.Gate(r)); err != nil {
					return nil, err
				}
			}
		}
	}
	dispatcher, err := webhook.NewSQL(ctx, db, webhook.Options{
		Store: st, Log: timeline, Secrets: vault, Version: updates.Build().Version, AllowNetworks: hooksAllowed,
		Retention: time.Duration(keep.Deliveries), Logger: log,
	})
	if err != nil {
		return nil, err
	}
	for _, r := range []reconcile.Reconciler{
		webhook.Reconciler(dispatcher), account.Reconciler(kinds), identity.PolicyReconciler(),
	} {
		if err := recs.Register(r); err != nil {
			return nil, err
		}
	}
	hookRunner := &hooks.Runner{Registry: hookReg, Events: timeline, Audit: timeline, Log: log}
	authorizer := auth.NewRoleAuthorizer(nil)
	var owners auth.Ownership
	ruleEngine := rules.NewEngine(rules.Options{
		Registry: hookReg, Facts: rules.StoreFacts{Store: st, Capabilities: svc.Capabilities, Machine: facts},
		Ownership: func() auth.Ownership { return owners },
	})
	for _, r := range ruleEngine.Reconcilers() {
		if err := recs.Register(r); err != nil {
			return nil, err
		}
	}
	// Notifications follow the timeline like webhooks, and reach the same
	// networks they may. People's own reach the users the identity service
	// keeps, once it exists.
	users := notify.Users(func() auth.Directory { return svc.Identity })
	notifier, err := notify.NewSQL(ctx, db, notify.Options{
		Store: st, Log: timeline, Secrets: vault, Registry: hookReg, Directory: users, Authorizer: authorizer, BrandName: "Racksail",
		Link: panelLink(cfg), AllowNetworks: hooksAllowed, Retention: time.Duration(keep.Deliveries), Logger: log,
		LocalRelay: func(ctx context.Context) (*notify.Relay, error) { return localRelay(ctx, svc.Capabilities) },
		// Emails wear the server's theme, or the reseller's a message names,
		// once the themes' files are kept.
		Theme: func(ctx context.Context) (*theme.Package, error) {
			return emailTheme(ctx, svc, st, store.ServerScope().String())
		},
		ThemeOf: func(ctx context.Context, owner string) (*theme.Package, error) {
			return emailTheme(ctx, svc, st, owner)
		},
	})
	if err != nil {
		return nil, err
	}
	svc.Notify = notifier
	for _, r := range notify.Reconcilers(notifier) {
		if err := recs.Register(r); err != nil {
			return nil, err
		}
	}
	catalogs, recipeEngine, err := newRecipes(cfg, st, kinds, reg, manager, agentClient, facts, reach, log)
	if err != nil {
		return nil, err
	}
	svc.Catalogs, svc.Recipes = catalogs, recipeEngine
	for _, r := range append(recipeEngine.Reconcilers(), catalogs.Reconciler()) {
		if err := recs.Register(r); err != nil {
			return nil, err
		}
	}
	// What an install or an upgrade makes waits for its installation, so
	// one that was refused isn't carried out by the resync.
	recs.AddGate(recipeEngine.Gate)
	// Accounts' add-ons run where the module that keeps accounts says,
	// once it has said.
	var accounts addons.Accounts
	addonRuntime, err := newAddonRuntime(ctx, cfg, db, st, hookReg, agentClient, timeline, runner, catalogs,
		func() addons.Accounts { return accounts }, log)
	if err != nil {
		return nil, err
	}
	svc.Addons = addonRuntime
	for _, r := range addonRuntime.Reconcilers() {
		if err := recs.Register(r); err != nil {
			return nil, err
		}
	}
	// The kinds installed add-ons add are there before anything reads or
	// reconciles their resources.
	addonRuntime.LoadKinds(ctx)
	// What updates and upgrades snapshot first is kept for a while.
	passing := maps.Clone(updates.Snapshots)
	maps.Copy(passing, recipes.Snapshots)
	pipeline, err := changeset.NewEngine(changeset.Options{
		Store: st, Kinds: kinds, Runner: runner, Jobs: queue, Events: timeline, Audit: timeline,
		Hooks: hookRunner, Authorizer: authorizer, Secrets: vault, Storage: changeSets,
		Retention: changeset.Retention{Finished: time.Duration(keep.ChangeSets)}, Log: log,
		// New resources go where the cluster's placement puts them.
		Place:   capabilities.Placer(svc.Capabilities),
		Passing: passing,
	})
	if err != nil {
		return nil, err
	}
	svc.Pipeline, svc.Hooks, svc.Authorizer, svc.Rules = pipeline, hookRunner, authorizer, ruleEngine
	// The updater confirms a new release once the panel's own parts work;
	// a module that fails to start is no reason to roll Racksail back.
	var coreHealth []api.HealthCheck
	healthy := func(ctx context.Context) error {
		// Every plan starts from what the agent says of the machine.
		if _, err := facts(ctx); err != nil {
			return fmt.Errorf("facts: %w", err)
		}
		for _, hc := range coreHealth {
			if err := hc.Check(ctx); err != nil {
				return fmt.Errorf("%s: %w", hc.Name, err)
			}
		}
		return nil
	}
	updater := updates.NewUpdater(updates.Options{
		Store: st, Agent: agentClient, Events: timeline, Hooks: hookRunner, Channel: updates.Channel(cfg.Updates.Channel),
		StateDir: cfg.Paths.State, OnStick: onStick, Logger: log,
		Submit: func(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error) {
			return pipeline.Submit(ctx, req)
		},
		Backup: db.CopyTo, Health: healthy,
	})
	if err := recs.Register(updater.Reconciler()); err != nil {
		return nil, err
	}
	// A server that runs from a USB stick has that to look after, too.
	var machine *power.Service
	sticks := stick.New(stick.Options{
		OnStick: onStick, Store: st, Agent: agentClient, Facts: facts, Capabilities: svc.Capabilities, Events: timeline, Audit: timeline, StateDir: cfg.Paths.State,
		Submit: pipeline.Submit, HashPassword: installer.HashPassword, Logger: log,
		Images: updater, Healthy: imageWorks(healthy, facts, cfg.Paths.State),
		Interrupts: func(ctx context.Context, rd store.Reader) ([]system.Effect, error) {
			return machine.Interrupts(ctx, rd)
		},
	})
	if err := recs.Register(sticks.Reconciler()); err != nil {
		return nil, err
	}
	svc.Stick = sticks
	machine = power.New(power.Options{
		Store: st, Agent: agentClient, Facts: facts, Jobs: queue, Capabilities: svc.Capabilities, CanStart: sticks.CanStart, Submit: pipeline.Submit, Logger: log,
	})
	if err := recs.Register(machine.Reconciler()); err != nil {
		return nil, err
	}
	svc.OwnCA = ownca.New(ownca.Options{
		Secrets: vault, Owner: machine.ID, Dir: filepath.Join(cfg.Paths.State, "tls"), Hostname: cfg.Panel.Hostname, Search: reach.domains, Log: log,
		Configured: cfg.Panel.TLSCert != "",
		Host: func() (string, error) {
			if f, err := facts(ctx); err == nil && f.Hostname != "" {
				return f.Hostname, nil
			}
			return os.Hostname()
		},
	})
	themeFiles, err := themes.NewSQLFiles(ctx, db)
	if err != nil {
		return nil, err
	}
	looks := themes.New(themes.Options{Files: themeFiles, Store: st, Log: log})
	svc.Themes = looks
	edgeLooks := newEdgeLook(looks, st, router, log)
	// The labels Racksail sets itself are kept from what isn't the panel's
	// own code, whatever the kind.
	for _, h := range slices.Concat(manager.Hooks(), addonRuntime.Hooks(), notifier.Hooks(), recipeEngine.Hooks(), looks.Hooks(), edgeLooks.Hooks(), hooks.ReservedLabelHooks(), publishing.ManagedHooks(), power.Hooks()) {
		if err := hookReg.Register(h); err != nil {
			return nil, err
		}
	}
	for _, m := range reg.All() {
		if hp, ok := m.(modules.HookProvider); ok {
			for _, h := range hp.Hooks(svc) {
				// People know a module's hooks by the module's name.
				if h.Label == "" && h.Owner == "module:"+m.Manifest().ID {
					h.Label = m.Manifest().Name
				}
				if err := hookReg.Register(h); err != nil {
					return nil, fmt.Errorf("module %s: %w", m.Manifest().ID, err)
				}
			}
		}
	}
	// Reseller grants cover their customers' accounts: the accounts say
	// whose they are, and a module that keeps resellers may say more.
	resellers, err := reg.Ownership(svc)
	if err != nil {
		return nil, err
	}
	ownership := account.NewOwnership(st, resellers)
	owners = ownership
	authorizer.SetOwnership(ownership)
	// The module that keeps resellers knows their own names for the panel;
	// the panel's own name stays the server's.
	hosts, err := reg.PanelHosts(svc)
	if err != nil {
		return nil, err
	}
	hosts = auth.ExceptOwn(hosts, cfg.Panel.Hostname)
	ids := identity.New(identity.Options{
		Store: people, Resources: st, Pipeline: pipeline, Refresh: runner.Enqueue, Secrets: vault, Channels: notifier.Env,
		Events: timeline, Audit: timeline, Hooks: hookRunner, Authorizer: authorizer, Hostname: cfg.Panel.Hostname, Port: panelPort(cfg), PanelHosts: hosts,
		SetupFile: filepath.Join(cfg.Paths.State, installer.SetupCodeFile), FailedAfter: failedAfter, Log: log,
	})
	// Users and sign-in providers are reconciled by the service that signs
	// people in, which only exists once the pipeline that changes them does.
	for _, r := range []reconcile.Reconciler{ids.UserReconciler(), ids.ProviderReconciler()} {
		if err := recs.Register(r); err != nil {
			return nil, err
		}
	}
	svc.Identity = ids.Directory()
	if accounts, err = reg.Accounts(svc); err != nil {
		return nil, err
	}
	// The edge is the core's, so publishing through it is too, whichever
	// modules are on.
	edges, err := newPublishing(ctx, cfg, db, svc, reg, router, authorizer, runner, sockets.edge != nil, log)
	if err != nil {
		return nil, err
	}
	svc.Publishing = edges
	for _, r := range edges.Reconcilers() {
		if err := recs.Register(r); err != nil {
			return nil, err
		}
	}
	for _, h := range edges.Hooks() {
		if err := hookReg.Register(h); err != nil {
			return nil, err
		}
	}
	if err := modules.ProvideCapabilities(svc.Capabilities, reg, svc); err != nil {
		return nil, err
	}
	// Rules take part in changes from the start; a rule that can't be
	// attached is reported in its status when it is next reconciled.
	if err := ruleEngine.Load(ctx, st); err != nil {
		log.Warn("some rules couldn't be attached", "error", err)
	}
	visits := newVisitors()
	attention, err := newInbox(ctx, db, svc, timeline, reg, manager, router, inbox.SecondStep{
		Open: func() (time.Time, bool) {
			since, open := visits.since()
			// A list of who may reach the panel keeps everyone else out.
			return since, open && len(cfg.Panel.AllowFrom) == 0
		},
		PasswordAlone: ids.PasswordAlone,
	}, log)
	if err != nil {
		return nil, err
	}
	answers, err := api.NewSQLAnswers(ctx, db)
	if err != nil {
		return nil, err
	}
	c = &core{
		log: log, agent: agentClient, modules: reg, manager: manager, services: svc, db: db, timeline: timeline, webhooks: dispatcher,
		queue: queue, runner: runner, inbox: attention, answers: answers, themes: looks, identity: ids, owners: ownership, hosts: hosts,
		base: ctx, cancel: cancel, publishing: edges, visitors: visits,
	}
	// These are what a new release must have working to confirm itself.
	coreHealth = []api.HealthCheck{
		{Name: "agent", Check: func(ctx context.Context) error { return checkAgent(ctx, agentClient) }},
		{Name: "database", Check: func(ctx context.Context) error {
			return db.Reader().PingContext(ctx)
		}},
		{Name: "jobs", Check: queue.Check},
		{Name: "reconcile", Check: runner.Check},
	}
	c.health = append(slices.Clone(coreHealth), []api.HealthCheck{
		{Name: "webhooks", Check: dispatcher.Check},
		{Name: "notifications", Check: notifier.Check},
		{Name: "modules", Check: func(ctx context.Context) error {
			failed := manager.Failed()
			ids := slices.Sorted(maps.Keys(failed))
			if len(ids) == 0 {
				return nil
			}
			return failed[ids[0]]
		}},
		// Only the panel on a server answers the console, from when it
		// starts to.
		{Name: "console_requests", Check: c.consoleRequests.Check, Active: func() bool { return c.consoleRequests.State().Started }},
		{Name: "console", Check: c.checkConsole},
	}...)
	c.health = append(c.health, moduleHealthChecks(reg, manager, svc)...)
	if onStick || fromBackup {
		if err := setUpAgain(ctx, agentClient, facts, manager, runner, cfg.Paths.State, c.work.Go, log); err != nil {
			log.Warn("setting the server up again after it started", "error", err)
		}
	}
	ready := make(chan struct{})
	svc.SetUp = ready
	if rebuilt := runner.Rebuilt; rebuilt == nil {
		close(ready)
	} else {
		runner.Rebuilt = func() { rebuilt(); close(ready) }
	}
	// A module that doesn't start is reported by the health check rather
	// than keeping the panel down, so it can still be turned off.
	if err := manager.Boot(ctx); err != nil {
		log.Warn("some modules didn't start; the health check lists them")
	}
	hookRunner.Notify(ctx, hooks.CoreBoot, auth.System("core"), nil)
	// Jobs start once every part has registered its job types; the ones a
	// previous run left behind are picked up again or marked interrupted.
	queue.Start()
	if firstSince {
		if err := noteStarted(cfg.Paths.State); err != nil {
			log.Warn("noting that the panel started with its settings from a backup", "error", err)
		}
	}
	// The resync puts back what drifts on the machine and carries out
	// changes whose apply job never ran.
	noteVersion(runner, cfg.Paths.State, updates.Build().Version, log)
	c.work.Go(func() { runner.Run(ctx, reconcile.ResyncInterval) })
	// Snapshots taken before changes that no change set keeps any more, as
	// after a stop at the wrong moment, are deleted at start and daily.
	c.work.Go(func() { pipeline.Run(ctx, changeset.SnapshotCollection) })
	c.work.Go(func() { dispatcher.Run(ctx) })
	c.work.Go(func() { notifier.Run(ctx) })
	c.work.Go(func() { timeline.Run(ctx, time.Hour) })
	// The sign-in policy follows its resource, and expired sessions go.
	c.work.Go(func() { ids.Run(ctx) })
	c.work.Go(func() { attention.Run(ctx, time.Minute) })
	// The files of themes' packages stay while a theme uses them, and a
	// while after.
	c.work.Go(func() { looks.Run(ctx) })
	// The edge's own pages wear the server's theme.
	c.work.Go(func() { edgeLooks.run(ctx) })
	// Modules become active as resources start to use them.
	c.work.Go(func() { manager.Run(ctx) })
	// Add-ons are watched for safe mode and crash loops, and reach the
	// panel through their gateway.
	addonRuntime.Load(ctx)
	c.work.Go(func() { addonRuntime.Run(ctx) })
	c.work.Go(func() { c.serveAddonGateway(ctx, sockets.addons) })
	// The update settings exist from the first start; then the updater
	// finishes an update the panel restarted onto and looks for releases.
	if err := updater.Boot(ctx); err != nil {
		log.Warn("setting up updates", "error", err)
	}
	c.work.Go(func() { updater.Run(ctx) })
	if err := sticks.Boot(ctx); err != nil {
		log.Warn("looking for the USB stick the server runs from", "error", err)
	}
	c.work.Go(func() { sticks.Run(ctx) })
	if err := machine.Boot(ctx); err != nil {
		log.Warn("noting when the server started; trying again until it works", "error", err)
		c.work.Go(func() { machine.Retry(ctx, time.Minute) })
	}
	// The official catalog is there from the first start; catalogs are
	// fetched daily while the marketplace is on, and what was installed
	// from them is checked every few minutes.
	if err := catalogs.Boot(ctx, pipeline.Submit); err != nil {
		log.Warn("adding the official catalog", "error", err)
	}
	c.work.Go(func() { catalogs.Run(ctx) })
	c.work.Go(func() { recipeEngine.Run(ctx) })
	// Certificates the edge renews reach the services that read them, and
	// sign-ins to what it publishes expire.
	c.work.Go(func() { edges.Run(ctx) })
	if err := timeline.Publish(ctx, events.Event{
		Type: events.PanelStarted.Name, Severity: events.PanelStarted.Severity, Scope: store.ServerScope(),
		Actor: auth.System("core"), Message: "Racksail " + updates.Build().Version + " started.",
	}); err != nil {
		log.Warn("recording that the panel started", "error", err)
	}
	// Drift the agent reports is put back as soon as it is found, rather
	// than at the next resync.
	if src, ok := agentClient.(agent.EventSource); ok {
		c.work.Go(func() { followAgent(ctx, src, runner, timeline, log) })
	}
	return c, nil
}

// versionFile in the panel's state directory names the version of Racksail
// that last went through every resource. It is empty from when another
// version starts until that one has gone through them too, so going back to
// the first in the meantime counts as an update as well.
const versionFile = "version-through"

// noteVersion has the runner tell what an update of Racksail sets up
// differently from what changed on the server by itself.
func noteVersion(runner *reconcile.Runner, stateDir, version string, log *slog.Logger) {
	file := filepath.Join(stateDir, versionFile)
	last, err := os.ReadFile(file)
	if err == nil && strings.TrimSpace(string(last)) == version {
		return
	}
	note := func(version string) {
		if err := os.WriteFile(file, []byte(version+"\n"), 0o600); err != nil {
			log.Warn("noting which version of Racksail set the server up", "error", err)
		}
	}
	note("")
	runner.Updated = func() { note(version) }
}

// openSecrets opens the secrets kept in the panel's state. Their key is
// sealed with systemd-creds through the agent, which on a server systemd
// hands the panel at start; see internal/secrets.
func openSecrets(ctx context.Context, cfg config.Config, log *slog.Logger, agentClient agent.Client) (*secrets.FileStore, error) {
	vault, err := secrets.Open(ctx, secrets.Options{
		Dir:            filepath.Join(cfg.Paths.State, "secrets"),
		CredentialsDir: os.Getenv("CREDENTIALS_DIRECTORY"),
		Sealer:         agent.KeySealer{Client: agentClient, Name: secrets.CredentialName},
		KeyFile:        filepath.Join(cfg.Paths.State, "secrets.key"),
		Log:            log,
	})
	if err != nil {
		return nil, err
	}
	info := vault.Info()
	log.Info("secrets ready", "key", info.Source, "protection", info.Protection, "new", info.Created)
	return vault, nil
}

// The edge's ports stay open while the panel publishes or keeps a
// certificate through it, whichever modules are on.
var _ modules.PortKeeper = (*publishing.Service)(nil)

// newPublishing builds the panel's publishing through the edge, which asks
// the panel about requests where the edge's panel route reaches it, and
// sends browsers to sign in where people reach the panel.
func newPublishing(ctx context.Context, cfg config.Config, db *store.DB, svc *modules.Services, reg *modules.Registry, router edge.Router,
	authorizer auth.Authorizer, runner *reconcile.Runner, socket bool, log *slog.Logger) (*publishing.Service, error) {
	sessions, err := publishing.NewSQLSessions(ctx, db)
	if err != nil {
		return nil, err
	}
	signedIn, _ := svc.Identity.(auth.SignInChecker)
	path := ""
	if socket {
		path = system.PanelSocket
	}
	return publishing.New(publishing.Options{
		Store: svc.Store, Capabilities: svc.Capabilities, Router: router, Users: svc.Identity, SignedIn: signedIn, Authorizer: authorizer,
		Sessions: sessions, Enqueue: runner.Enqueue, Hostname: cfg.Panel.Hostname, GoesBy: svc.OwnCA.GoesBy, RunDir: cfg.Paths.Run, Themes: svc.Themes, Log: log,
		Panel: func() (edge.Upstream, error) {
			return edge.PanelUpstream(cfg.Panel.Listen, path, !cfg.Panel.Insecure)
		},
		PanelURL:  func() string { return panelURL(cfg) },
		PanelAt:   func(host string) string { return panelAt(cfg, host) },
		UsedPorts: modules.UsedPortsOf(reg),
		PortFree:  func(port int) bool { return portFree(cfg.Edge.HTTPS, port) },
	}), nil
}

// portFree reports whether nothing listens on a port of the addresses the
// edge serves HTTPS on, which it would then serve something at.
func portFree(https string, port int) bool {
	host, _, err := net.SplitHostPort(https)
	if err != nil {
		return true
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return !errors.Is(err, syscall.EADDRINUSE)
	}
	ln.Close()
	return true
}

// failedAfter is how long a failed sign-in takes, which is more than a
// directory in the same network needs to say what it thinks of a password.
const failedAfter = time.Second

// panelURL is where browsers reach the panel: under its hostname on the
// edge, which serves it there while it serves anything, and otherwise on
// the panel's own port.
func panelURL(cfg config.Config) string {
	if h := cfg.Panel.Hostname; h != "" && h != "localhost" && !cfg.Panel.Insecure {
		return "https://" + h
	}
	if link := panelLink(cfg); link != nil {
		return strings.TrimSuffix(link(events.Event{}), "/")
	}
	return ""
}

// panelPort is the port the panel listens on, or nothing when what it
// listens at doesn't read.
func panelPort(cfg config.Config) string {
	_, port, err := net.SplitHostPort(cfg.Panel.Listen)
	if err != nil {
		return ""
	}
	return port
}

// panelAt is where a browser that reaches the server at host, a name or an
// address, reaches the panel: on the panel's own port there, as it listens
// on every address unless it is told to keep to one.
func panelAt(cfg config.Config, host string) string {
	addr, port, err := net.SplitHostPort(cfg.Panel.Listen)
	if err != nil {
		return ""
	}
	if ip, err := netip.ParseAddr(addr); err == nil && !ip.IsUnspecified() {
		if ip.IsLoopback() {
			// Browsers elsewhere reach it through the edge.
			return panelURL(cfg)
		}
		host = addr
	}
	if host == "" {
		return ""
	}
	scheme := "https"
	if cfg.Panel.Insecure {
		scheme = "http"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// background runs f as part of the core's background work, which stop
// ends and waits for.
func (c *core) background(f func(ctx context.Context)) {
	c.work.Go(func() { f(c.base) })
}

// serverAddresses lists the server's addresses, as the network module keeps
// them: none while it is off.
func (c *core) serverAddresses(ctx context.Context) ([]capabilities.NetworkAddress, error) {
	addrs, err := capabilities.Addresses.Get(c.services.Capabilities)
	if capabilities.ErrUnavailable.Is(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return addrs.Addresses(ctx, c.services.Store, capabilities.AddressFilter{})
}

// handler serves the API, with what the edge asks the panel about requests
// to what it publishes in front of it.
func (c *core) handler(apiServer *api.Server) http.Handler {
	return c.publishing.Handler(apiServer.Handler())
}

// localRelay returns the server's own mail server as the relay for the
// panel's mail, while the mail module is on to provide it.
func localRelay(ctx context.Context, caps *capabilities.Registry) (*notify.Relay, error) {
	mail, err := capabilities.Mail.Get(caps)
	if err != nil {
		// Without the mail module there is no mail server of the server's
		// own, and email waits for a relay.
		return nil, nil
	}
	sub, err := mail.Submission(ctx)
	if err != nil {
		return nil, fmt.Errorf("the mail module can't take the panel's mail: %w", err)
	}
	return &notify.Relay{
		Host: sub.Host, Port: sub.Port, Security: sub.Security, Username: sub.Username, Password: sub.Password,
		From: sub.From, FromName: sub.FromName, HELO: sub.HELO,
	}, nil
}

// emailTheme is the theme an owner's emails wear: its own, the server's,
// or Racksail's, and Racksail's until the themes' files are kept.
func emailTheme(ctx context.Context, svc *modules.Services, rd store.Reader, owner string) (*theme.Package, error) {
	if svc.Themes == nil {
		return nil, nil
	}
	return svc.Themes.ThemeOf(rd)(ctx, owner)
}

// moduleHealthChecks returns the health checks modules declare, named
// "<module id>.<check>". Each runs only while its module is on or active.
func moduleHealthChecks(reg *modules.Registry, manager *modules.Manager, svc *modules.Services) []api.HealthCheck {
	var out []api.HealthCheck
	for _, m := range reg.All() {
		hp, ok := m.(modules.HealthProvider)
		if !ok {
			continue
		}
		id := m.Manifest().ID
		for _, hc := range hp.HealthChecks() {
			out = append(out, api.HealthCheck{
				Name: id + "." + hc.Name,
				Active: func() bool {
					s := manager.State(id)
					return s == modules.StateOn || s == modules.StateActive
				},
				Check: func(ctx context.Context) error { return hc.Check(ctx, svc) },
			})
		}
	}
	return out
}

// stopTimeout bounds how long stopping waits for running jobs and the
// background work to wind down.
const stopTimeout = 30 * time.Second

// stop stops the background work and the jobs running here, then the
// modules that are running, and closes the database once nothing writes to
// it any more. Jobs it stops are picked up again when the panel starts.
func (c *core) stop(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	c.cancel()
	if err := c.queue.Stop(ctx); err != nil {
		c.log.Warn("stopping the job queue", "error", err)
	}
	done := make(chan struct{})
	go func() {
		c.work.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		c.log.Warn("the reconcile queue, webhook deliveries, the timeline's pruning or following the agent didn't stop in time")
	}
	c.manager.Shutdown(ctx)
	if err := c.db.Close(); err != nil {
		c.log.Warn("closing the panel database", "error", err)
	}
}

// apiServer builds the panel API with the embedded UI, reachable only from
// panel.allow_from when it is set. Without an authenticator it refuses what
// needs a signed-in user, unless dev signs every request in as the
// developer.
func (c *core) apiServer(authn auth.Authenticator, dev bool) (*api.Server, error) {
	cfg := c.services.Config
	allow, err := cfg.Panel.AllowedNetworks()
	if err != nil {
		return nil, err
	}
	assets, built := webui.Assets()
	if !built {
		c.log.Info("this binary has no web UI; the panel serves a page explaining how to build it")
	}
	states := func() map[string]modules.State { return c.manager.States() }
	var strict func(*http.Request) bool
	var signedInAt func(*http.Request, *auth.Actor)
	if c.front != nil {
		strict = c.front.strict
		signedInAt = func(r *http.Request, actor *auth.Actor) {
			c.front.reached(r, func() bool {
				return c.services.Authorizer.Authorize(r.Context(), actor, publishingapi.PermAuthorityReplace, auth.Target{Scope: store.ServerScope()}) == nil
			})
		}
	}
	return api.New(api.Options{
		Auth: authn, Dev: dev, Modules: c.modules, Services: c.services, Timeline: c.timeline, Webhooks: c.webhooks,
		Identity: c.identity, Accounts: c.owners, PanelHosts: c.hosts, ModuleStates: states,
		Inbox: c.inbox, Health: c.health, AllowFrom: allow, RateLimit: api.RateLimit{PerActor: cfg.API.RateLimit, PerAddress: cfg.API.AnonymousRateLimit},
		StrictTransport: strict, SignedInAt: signedInAt, ReachedFrom: c.visitors.came, Stranger: c.visitors.stranger,
		Metrics: c.metrics, Answers: c.answers, Themes: c.themes, UI: webui.Handler(assets), Log: c.log,
	}), nil
}

// metrics reports how the job queue, the reconcile queue and webhook
// deliveries are doing, for GET /api/v1/metrics.
func (c *core) metrics(ctx context.Context) ([]api.Metric, error) {
	q, err := c.queue.Stats(ctx)
	if err != nil {
		return nil, err
	}
	d, err := c.webhooks.Stats(ctx)
	if err != nil {
		return nil, err
	}
	published, err := c.timeline.LastSeq(ctx)
	if err != nil {
		return nil, err
	}
	r := c.runner.Stats()
	cr := c.consoleRequests.State()
	gauge := func(name, help string, v float64) api.Metric { return api.Metric{Name: name, Help: help, Value: v} }
	counter := func(name, help string, v int64) api.Metric {
		return api.Metric{Name: name, Help: help, Counter: true, Value: float64(v)}
	}
	flag := func(name, help string, on bool) api.Metric {
		if on {
			return gauge(name, help, 1)
		}
		return gauge(name, help, 0)
	}
	out := []api.Metric{
		gauge("racksail_jobs_queued", "Jobs waiting for a worker.", float64(q.Queued)),
		gauge("racksail_jobs_waiting", "Jobs waiting for a later time, such as automatic retries.", float64(q.Waiting)),
		gauge("racksail_jobs_running", "Jobs running now.", float64(q.Running)),
		gauge("racksail_jobs_oldest_queued_seconds", "How long the job that has waited longest for a worker has waited.", q.OldestQueued.Seconds()),
		counter("racksail_jobs_started_total", "Jobs started.", q.Started),
		counter("racksail_jobs_succeeded_total", "Jobs that succeeded.", q.Succeeded),
		counter("racksail_jobs_failed_total", "Jobs that failed.", q.Failed),
		counter("racksail_jobs_canceled_total", "Jobs that were canceled.", q.Canceled),
		gauge("racksail_reconcile_queued", "Resources waiting to be reconciled.", float64(r.Queued)),
		gauge("racksail_reconcile_waiting", "Resources waiting for a later time to be reconciled, such as retries.", float64(r.Waiting)),
		gauge("racksail_reconcile_retrying", "Resources whose last reconciles failed.", float64(r.Retrying)),
		gauge("racksail_reconcile_running", "Reconciles running now.", float64(r.Running)),
		counter("racksail_reconciles_total", "Reconciles that ran.", r.Reconciles),
		counter("racksail_reconcile_failures_total", "Reconciles that failed.", r.Failures),
		counter("racksail_drift_total", "Times the server was found to differ from a resource's settings.", r.Drift),
		counter("racksail_reconcile_resyncs_total", "Passes that queued every resource to be reconciled again.", r.Resyncs),
		gauge("racksail_webhook_deliveries_pending", "Webhook deliveries waiting to be sent, or sent again.", float64(d.Pending)),
		gauge("racksail_webhook_events_behind", "Events not yet turned into webhook deliveries.", float64(d.Lag)),
		counter("racksail_webhook_attempts_total", "Attempts to send webhook deliveries.", d.Attempts),
		counter("racksail_webhook_attempts_succeeded_total", "Attempts the receiver accepted.", d.Succeeded),
		counter("racksail_webhook_attempts_failed_total", "Attempts that failed.", d.Failed),
		counter("racksail_webhook_deliveries_failed_total", "Deliveries given up on.", d.GaveUp),
		// Sequence numbers are never reused, so the last one counts every
		// event the timeline took.
		counter("racksail_events_total", "Events published.", published),
		flag("racksail_console_requests_serving", "Whether the panel answers what the server's console asks of it: 1 when it does.", cr.Serving),
		flag("racksail_console_requests_polling", "Whether the panel looks for the console's requests on a timer, as it can't watch their directory: 1 when it does.", cr.Polling),
		counter("racksail_console_requests_answered_total", "Requests from the server's console the panel answered.", cr.Answered),
		counter("racksail_console_requests_dropped_total", "Requests from the server's console found after it stopped waiting for them.", cr.Dropped),
		counter("racksail_console_requests_stopped_total", "Times answering the server's console stopped on an error.", cr.Stopped),
	}
	// The first console is left out while the agent can't say how it is,
	// which the agent's health check reports.
	ctx, cancel := context.WithTimeout(ctx, consoleStateTimeout)
	defer cancel()
	if st, err := c.consoleState(ctx); err == nil {
		out = append(out, flag("racksail_console_running", "Whether the server's first console, which shows the status screen, runs: 1 when it does.", st.Active()))
	}
	return out, nil
}

// consoleStateTimeout bounds asking the agent how the first console is,
// so the metrics never wait long for it.
const consoleStateTimeout = 2 * time.Second

// consoleState asks the agent how the server's first console is, the
// status screen on servers the image, the install script or the package set
// up.
func (c *core) consoleState(ctx context.Context) (system.UnitState, error) {
	return agent.UnitStatus.Call(ctx, c.agent, agent.UnitStatusInput{Name: motd.ConsoleUnit}, agent.CallOptions{})
}

// checkAgent fails while the agent doesn't answer. It only asks whether the
// agent runs: describing the machine starts programs, which can take a busy
// or a slow server longer than a health check may, and the report then said
// the agent was gone. A client that can't ask that, as development's, has
// the agent describe the machine.
func checkAgent(ctx context.Context, client agent.Client) error {
	if c, ok := client.(interface {
		Health(ctx context.Context) (agent.Health, error)
	}); ok {
		_, err := c.Health(ctx)
		return err
	}
	_, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	return err
}

// checkConsole fails while the server's first console has failed, as when
// what it runs stopped too often for systemd to start it again, so the
// server's own screen shows nothing. A console that runs, or a server
// without one, passes.
func (c *core) checkConsole(ctx context.Context) error {
	st, err := c.consoleState(ctx)
	if err != nil {
		return err
	}
	if st.Failed() {
		return fmt.Errorf("the server's first console stopped and systemd doesn't start it again: systemctl restart %s brings it back, and journalctl -u %s says why it stopped", motd.ConsoleUnit, motd.ConsoleUnit)
	}
	return nil
}

// newHTTPServer returns a server with sensible limits for the panel. When
// it shuts down, the API's live streams and waits end, so shutting down
// doesn't wait for clients that would stay connected.
func newHTTPServer(addr string, handler http.Handler, apiServer *api.Server, log *slog.Logger) *http.Server {
	srv := bounds(&http.Server{
		Addr: addr, Handler: handler,
		ErrorLog: errorLog(log),
	})
	srv.RegisterOnShutdown(apiServer.Close)
	return srv
}

// errorLog is where a server strangers reach logs what went wrong with their
// connections, as long as that isn't too much.
func errorLog(l *slog.Logger) *log.Logger {
	return slog.NewLogLogger(quietHandshakes{logspace.Sparing(l.Handler())}, slog.LevelWarn)
}

// quietHandshakes logs the TLS handshakes the panel's server couldn't
// finish at debug level rather than as warnings: a browser that doesn't
// trust the panel's own certificate yet ends every connection so, as
// scanners do, and neither is the server's fault, while the warnings would
// bury the ones that are.
type quietHandshakes struct{ slog.Handler }

func (h quietHandshakes) Handle(ctx context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, "http: TLS handshake error") {
		if !h.Handler.Enabled(ctx, slog.LevelDebug) {
			return nil
		}
		r.Level = slog.LevelDebug
	}
	return h.Handler.Handle(ctx, r)
}
