package cluster

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

//go:embed manifest.yaml
var manifest []byte

// Events the module publishes beyond its kinds' own.
const (
	EventJoined   = "cluster.server.joined"
	EventOnline   = "cluster.server.online"
	EventOffline  = "cluster.server.offline"
	EventUpgraded = "cluster.server.upgraded"
	EventMoved    = "cluster.resource.moved"
)

// JoinedData is what cluster.server.joined carries.
type JoinedData struct {
	Server   store.ID `json:"server"`
	Name     string   `json:"name"`
	Hostname string   `json:"hostname,omitempty"`
}

// ServerData is what cluster.server.online and cluster.server.offline
// carry.
type ServerData struct {
	Server store.ID `json:"server"`
	Name   string   `json:"name"`
}

// UpgradedData is what cluster.server.upgraded carries.
type UpgradedData struct {
	Server store.ID `json:"server"`
	Name   string   `json:"name"`
	From   string   `json:"from,omitempty"`
	To     string   `json:"to"`
}

// Events of moves and standby pairs.
const (
	EventMoveCopied        = "cluster.move.copied"
	EventMoveCutOver       = "cluster.move.cut_over"
	EventMoveFinished      = "cluster.move.finished"
	EventMoveFailed        = "cluster.move.failed"
	EventStandbyCopied     = "cluster.standby.copied"
	EventStandbyFailedOver = "cluster.standby.failed_over"
	EventStandbyFailedBack = "cluster.standby.failed_back"
	EventStandbyFailed     = "cluster.standby.failed"
)

// MoveData is what a move's events carry.
type MoveData struct {
	Move    store.ID `json:"move"`
	Account store.ID `json:"account"`
	// From and To are the servers; empty for the panel's own.
	From store.ID `json:"from,omitempty"`
	To   store.ID `json:"to,omitempty"`
}

// StandbyData is what a standby pair's events carry.
type StandbyData struct {
	Pair    store.ID `json:"pair"`
	Name    string   `json:"name"`
	Primary store.ID `json:"primary,omitempty"`
	Standby store.ID `json:"standby"`
}

// MovedData is what cluster.resource.moved carries.
type MovedData struct {
	Resource store.ID `json:"resource"`
	// Server is where the resource runs now; empty for the panel's own.
	Server store.ID `json:"server,omitempty"`
}

// hookOwner registers the module's hooks.
const hookOwner = "module:cluster"

// Module is the multi-server module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, given when the module's hooks,
	// capabilities or API are set up and when it starts.
	svc *modules.Services
	// hub is the listener the servers' agents join and connect to.
	hub hub
	// joinMu has join tokens redeemed one at a time, so a token works
	// once.
	joinMu sync.Mutex
	// shipping has the standby panel shipped once at a time, by the
	// minute and by Ship now.
	shipping sync.Mutex
	// listen, when set, is where the hub listens instead of the hub port
	// on the panel's address; tests use it.
	listen string
	// upgrading keeps two upgrades of one server from running at once.
	upgrading sync.Map
	// moving keeps two copies or cutovers of one move or standby pair
	// from running at once.
	moving sync.Map
	// queue is the job queue the module's job types are registered on.
	queue jobs.Queue
	// collected is when leftover snapshots were last looked for on the
	// servers.
	collected time.Time
	// watch stops the loop that has the servers read again now and then,
	// and done closes when it has stopped.
	watch context.CancelFunc
	done  chan struct{}
	// litestreamDown is since when the module has seen the standby
	// panel's Litestream not running, while it hasn't.
	litestreamMu   sync.Mutex
	litestreamDown time.Time
	// edges are the links to the joined servers' edges, which serve what
	// runs on those servers.
	edges edgeLinks
	// portsMu has the servers' cluster port sets synced once at a time,
	// and opened holds what each server's sets were last synced to.
	portsMu sync.Mutex
	opened  map[store.ID][]portElement
	// ttlsKept is when the DNS records of each standby pair's accounts
	// were last kept short.
	ttlsKept sync.Map
	// failedOverAlone is when each standby pair last set off a failover on
	// its own, which it tries again only once as long has gone by.
	failedOverAlone sync.Map
}

// refreshEvery is how often each server's health and capacity are read.
const refreshEvery = time.Minute

// New returns the module.
func New() *Module { return &Module{Base: modules.NewBase(manifest)} }

func init() {
	modules.Register(registered)
	agent.RenderUnit(LitestreamUnit)
	// Root restores the panel's database with Litestream when a standby
	// takes over, so nothing but the release pinned here is unpacked where
	// it runs from.
	agent.Guard(modules.RuntimeDir("litestream", ""))
	for arch := range litestreamRelease.Files {
		a, _ := litestreamArchive(arch)
		a.Dest = LitestreamDir()
		agent.PinArchive(*a)
	}
}

// registered is the module the binary runs.
var registered = New()

// use keeps the panel's services. The API document is exported with
// services that hold nothing, which the module leaves alone; a panel made
// later, as tests make several, takes over from the one before.
func (m *Module) use(svc *modules.Services) {
	if svc == nil || svc.Store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.svc = svc
	if svc.Jobs != nil && m.queue != svc.Jobs {
		for _, t := range []jobs.Type{
			{Name: jobMove, Timeout: longestCopy, Run: m.runMoveJob},
			{Name: jobStandbyCopy, Timeout: 12 * time.Hour, Run: m.runStandbyCopy},
			{Name: jobStandbyFailover, Timeout: 12 * time.Hour, Run: m.runStandbyFailover},
		} {
			if err := svc.Jobs.Handle(t); err != nil && svc.Log != nil {
				svc.Log.Warn("registering a job type", "type", t.Name, "error", err)
			}
		}
		m.queue = svc.Jobs
	}
}

// services returns the panel's services, or nil before the module was
// given them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	srv, mv, pair, panel := &serverReconciler{m: m}, &moveReconciler{m: m}, &standbyReconciler{m: m}, &panelStandbyReconciler{m: m}
	return []reconcile.Reconciler{
		merged(reconcile.Typed(Server, srv), srv),
		reconcile.Typed(Placement, &placementReconciler{m: m}),
		merged(reconcile.Typed(Move, mv), mv),
		merged(reconcile.Typed(Standby, pair), pair),
		merged(reconcile.Typed(PanelStandby, panel), panel),
	}
}

// Capabilities implements modules.CapabilityProvider: the cluster's servers
// for the modules that place work on them, and the hub for monitoring.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Servers.Provide(&servers{m: m}),
		capabilities.Monitoring.Provide(monitoringTargets{m: m}),
	}
}

// Hooks implements modules.HookProvider: whatever is placed on a server of
// the cluster by hand must go where it can run, a server that still hosts
// accounts can't be removed, and what a standby pair keeps another copy of
// can't be deleted until it fails back.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	validate := func(point string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{Point: hooks.Point(point), Kind: hooks.Validate, Owner: hookOwner, Failure: hooks.Block, Deadline: 5 * time.Second, OnValidate: fn}
	}
	regs := []hooks.Registration{
		validate("*.*.create.validate", m.checkPlacement),
		validate("cluster.server.delete.validate", m.checkRemovable),
		validate("cluster.server.create.validate", m.checkTokenSource),
		validate("cluster.server.update.validate", m.checkTokenSource),
		validate("cluster.move.create.validate", m.checkMove),
		validate("cluster.standby.create.validate", m.checkStandby),
		validate("cluster.standby.update.validate", m.checkStandby),
		validate("cluster.standby.delete.validate", m.checkStandbyRemoval),
		validate("*.*.delete.validate", m.checkOldCopy),
		validate("cluster.panel_standby.create.validate", m.checkPanelStandbyHook),
		validate("cluster.panel_standby.update.validate", m.checkPanelStandbyHook),
	}
	for _, op := range []string{"create", "update", "delete"} {
		regs = append(regs, hooks.Registration{
			Point: hooks.KindPoint(Server.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
			Failure: hooks.Block, Deadline: 10 * time.Second, OnModify: m.serverPlan,
		})
	}
	regs = append(regs, hooks.Registration{
		Point: hooks.KindPoint(modules.Kind.Name(), "update", changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
		Failure: hooks.Block, Deadline: 10 * time.Second, OnModify: m.moduleOpenings,
	})
	// A site on another server can't run on a runtime from the builder,
	// when the panel has web hosting's sites at all.
	if svc != nil && svc.Kinds != nil {
		if _, ok := svc.Kinds.Get(webSiteKind); ok {
			regs = append(regs, validate(webSiteKind+".create.validate", m.checkBuilt), validate(webSiteKind+".update.validate", m.checkBuilt))
		}
	}
	// A machine with ISO images or network cards can't run on another
	// server, when the panel has the virtual machines module's machines.
	if svc != nil && svc.Kinds != nil {
		if _, ok := svc.Kinds.Get(machineKind); ok {
			regs = append(regs, validate(machineKind+".create.validate", m.checkMachine), validate(machineKind+".update.validate", m.checkMachine))
		}
	}
	// New backup policies also back up to the standbys' destinations, when
	// the panel has the backups module's policies at all.
	if svc != nil && svc.Kinds != nil {
		if _, ok := svc.Kinds.Get(backupPolicyKind); ok {
			regs = append(regs, hooks.Registration{
				Point: hooks.KindPoint(backupPolicyKind, "create", changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
				Priority: 10, Failure: hooks.Allow, Deadline: time.Second, OnModify: m.standbyDestinations,
			})
		}
	}
	return regs
}

// backupPolicyKind is the backups module's policy, which the standby pairs'
// destinations are added to.
const backupPolicyKind = "backups.policy"

// checkPanelStandbyHook refuses a standby panel on a server that isn't a
// joined server of the cluster.
func (m *Module) checkPanelStandbyHook(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	rd := readerOf(ctx, m.services())
	if ch == nil || rd == nil {
		return nil
	}
	var spec PanelStandbySpec
	if err := json.Unmarshal(ch.After, &spec); err != nil {
		return err
	}
	return m.checkPanelStandby(ctx, rd, spec)
}

// serverPlan adds what a server of the cluster needs beyond itself: the
// panel's firewall opened to it and, while it has the dns role, a
// secondary of every zone on it.
func (m *Module) serverPlan(ctx context.Context, c *hooks.Context) error {
	if err := m.serverOpenings(ctx, c); err != nil {
		return err
	}
	return m.serverSecondaries(ctx, c)
}

// moduleOpenings closes the panel's firewall to the cluster's servers when
// the module is turned off, since the hub stops, and opens it again when
// the module is turned back on.
func (m *Module) moduleOpenings(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if svc == nil || !ok {
		return nil
	}
	fw, err := capabilities.Firewall.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var before, after modules.ModuleSpec
		if json.Unmarshal(ch.After, &after) != nil || after.Module != m.Manifest().ID {
			continue
		}
		_ = json.Unmarshal(ch.Before, &before)
		if before.Enabled == after.Enabled {
			continue
		}
		list, err := listServers(ctx, rd)
		if err != nil {
			return err
		}
		panelPrivate := m.panelPrivate(ctx)
		for _, s := range list {
			if s.Deleted() {
				continue
			}
			var changes []changeset.Change
			if after.Enabled {
				changes, err = fw.Open(ctx, rd, capabilities.OpeningsRequest{
					Owner: capabilities.Owner{ID: s.ID, Kind: Server.Name(), Scope: s.Scope}, Openings: openingsFor(s.Spec, panelPrivate),
				})
			} else {
				changes, err = fw.Close(ctx, rd, s.ID)
			}
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
	}
	return nil
}

// serverOpenings opens the panel's firewall to each server of the cluster:
// the hub, which a server joins and connects to, and Incus's port for
// moving virtual machines, from the server's own address only. A server
// whose address isn't known yet may reach the hub from anywhere, which
// asks for its token or its certificate before anything else. The network
// module is always on, so the firewall is there; a panel without it, as in
// tests, opens nothing.
func (m *Module) serverOpenings(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if svc == nil || !ok {
		return nil
	}
	fw, err := capabilities.Firewall.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	panelPrivate := m.panelPrivate(ctx)
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var changes []changeset.Change
		var spec ServerSpec
		if ch.Op == changeset.OpDelete || len(ch.After) == 0 {
			changes, err = fw.Close(ctx, rd, ch.ID)
		} else if err = json.Unmarshal(ch.After, &spec); err == nil {
			changes, err = fw.Open(ctx, rd, capabilities.OpeningsRequest{
				Owner: capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}, Openings: openingsFor(spec, panelPrivate),
			})
		}
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// openingsFor is what the panel's firewall lets in from a server: from its
// address, which is where its agent connects from as long as it reaches
// the panel on the network that address is on (joinHost). A server on a
// private network the panel isn't on reaches the panel's public name from
// another address, so the hub is open to every address for it, where
// joining still needs the token and connecting a certificate.
func openingsFor(spec ServerSpec, panelPrivate bool) []capabilities.FirewallOpening {
	hubOpening := capabilities.FirewallOpening{Name: "hub", Protocol: "tcp", Port: agent.DefaultHubPort,
		Description: "The cluster's hub, for the server " + spec.Name}
	a, err := netip.ParseAddr(spec.Address)
	if err != nil || (a.IsPrivate() && !panelPrivate) {
		return []capabilities.FirewallOpening{hubOpening}
	}
	from := []netip.Prefix{netip.PrefixFrom(a, a.BitLen())}
	hubOpening.From = from
	return []capabilities.FirewallOpening{hubOpening, {
		Name: "migration", Protocol: "tcp", Port: system.MigrationPort, From: from,
		Description: "Incus, for virtual machines moving to the server " + spec.Name,
	}}
}

// checkRemovable refuses removing a server that anything is still placed
// on, accounts or any other resource: once it is gone, their reconciles and
// actions would go to a server that isn't there. Nor can the standby
// panel's server go, or one an unfinished move goes from or to.
func (m *Module) checkRemovable(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Server.Name() {
		return nil
	}
	svc := m.services()
	rd := readerOf(ctx, svc)
	if rd == nil {
		return nil
	}
	reg := store.Kinds()
	if svc != nil && svc.Kinds != nil {
		reg = svc.Kinds
	}
	n, example, err := placedOn(ctx, rd, reg, ch.ID)
	if err != nil {
		return err
	}
	name := string(ch.ID)
	if s, err := Server.Get(ctx, rd, ch.ID); err == nil {
		name = s.Spec.Name
	}
	if n > 0 {
		return ErrServerHosts.New("server", name, "count", n, "example", example)
	}
	// Removing the module removes moves and the standby panel before the
	// servers, in the same change set, so these are gone by then.
	panels, _, err := PanelStandby.List(ctx, rd, store.Query{Limit: 1})
	if err != nil {
		return err
	}
	for _, p := range panels {
		if !p.Deleted() && p.Spec.Server == ch.ID {
			return ErrServerPanel.New("server", name)
		}
	}
	moves, _, err := Move.List(ctx, rd, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, mv := range moves {
		if !mv.Deleted() && mv.Status.Stage != StageFinished && (mv.Spec.To == ch.ID || mv.Status.From == ch.ID) {
			return ErrServerMoving.New("server", name, "move", string(mv.ID), "account", string(mv.Spec.Account))
		}
	}
	return nil
}

// serverSecondaries keeps a secondary of every zone on each joined server
// with the dns role, through the DNS module, and removes it when the
// server loses the role or leaves. The secondary copies the zones from the
// panel's own address on the network the servers share, and answers on the
// server's address and its public addresses, where resolvers reach it;
// the cluster opens DNS there to everyone (placedPorts).
func (m *Module) serverSecondaries(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	rd, ok := store.ReaderFrom(ctx)
	if svc == nil || !ok {
		return nil
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	secondaries, ok := dns.(capabilities.DNSSecondaries)
	if !ok {
		return nil
	}
	var primaries []netip.Addr
	if own := m.panelAddress(ctx); own.IsValid() {
		primaries = []netip.Addr{own}
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec ServerSpec
		_ = json.Unmarshal(ch.After, &spec)
		joined := false
		if s, err := Server.Get(ctx, rd, ch.ID); err == nil {
			joined = s.Status.JoinedAt != nil
		}
		addr, addrErr := netip.ParseAddr(spec.Address)
		var changes []changeset.Change
		if ch.Op != changeset.OpDelete && joined && addrErr == nil && slices.Contains(spec.Roles, RoleDNS) {
			// Its address first, which copies the zones.
			addresses := []netip.Addr{addr}
			for _, v := range spec.PublicAddresses {
				if a, err := netip.ParseAddr(v); err == nil && !slices.Contains(addresses, a) {
					addresses = append(addresses, a)
				}
			}
			changes, err = secondaries.Secondary(ctx, rd, capabilities.DNSSecondaryRequest{
				Owner: capabilities.Owner{ID: ch.ID, Kind: Server.Name(), Scope: ch.Scope}, Server: ch.ID,
				Title: "Cluster server " + spec.Name, Addresses: addresses, Primaries: primaries,
			})
		} else {
			changes, err = secondaries.DropSecondary(ctx, rd, ch.ID)
		}
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// placedOn counts the resources of every kind placed on a server, and
// names one of them for the message. What the cluster made for the server
// itself, such as its DNS secondary, goes with it and doesn't count.
func placedOn(ctx context.Context, rd store.Reader, reg *store.KindRegistry, server store.ID) (int, string, error) {
	n, example := 0, ""
	for _, k := range reg.All() {
		info := k.Info()
		cursor := ""
		for {
			page, err := rd.List(ctx, store.Query{Kind: info.Name, Server: &server, Cursor: cursor, Limit: store.MaxLimit})
			if err != nil {
				return 0, "", err
			}
			for _, r := range page.Items {
				if r.Deleted() || r.Server != server || r.Labels[capabilities.OwnerLabel] == string(server) {
					continue
				}
				if n == 0 {
					example = strings.ToLower(info.Title) + " " + string(r.ID)
				}
				n++
			}
			if page.Next == "" {
				break
			}
			cursor = page.Next
		}
	}
	return n, example, nil
}

// checkTokenSource refuses join tokens set by anything but the module's own
// API, which checks the join permission and the longest lifetime: through
// the generic endpoints, anyone allowed to edit servers could otherwise
// make a token of their own choosing that works for years.
func (m *Module) checkTokenSource(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Server.Name() || tokensGranted(ctx) {
		return nil
	}
	if after := tokenRef(ch.After); after != "" && after != tokenRef(ch.Before) {
		return ErrTokenByHand.New()
	}
	return nil
}

// tokenRef reads the join token reference of a server's spec.
func tokenRef(raw json.RawMessage) string {
	var spec struct {
		JoinToken string `json:"joinToken"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &spec) != nil {
		return ""
	}
	return spec.JoinToken
}

// tokenGrant marks the context of the module's own API calls that give a
// server a join token.
type tokenGrant struct{}

// grantTokens lets the change sets submitted with ctx set join tokens.
func grantTokens(ctx context.Context) context.Context {
	return context.WithValue(ctx, tokenGrant{}, true)
}

func tokensGranted(ctx context.Context) bool {
	ok, _ := ctx.Value(tokenGrant{}).(bool)
	return ok
}

// Start implements modules.Starter: the hub starts when the cluster has
// servers.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.interruptedMoves(ctx)
	m.interruptedStandbys(ctx)
	m.promotedPanel(ctx)
	servers, err := listServers(ctx, svc.Store)
	if err != nil {
		return err
	}
	for _, s := range servers {
		if !s.Deleted() {
			if _, _, err := m.ensureHub(ctx); err != nil && svc.Log != nil {
				svc.Log.Warn("the cluster's hub didn't start", "error", err)
			}
			break
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.watch == nil {
		watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		m.watch, m.done = cancel, make(chan struct{})
		go m.refresh(watchCtx, m.done)
	}
	return nil
}

// refresh has every server reconciled now and then, which reads whether
// it answers and how much room it has, and the placement settings after
// them, which say where the next account goes. Between those readings, it
// opens the ports database servers take other servers' connections on as
// soon as what they serve changes.
func (m *Module) refresh(ctx context.Context, done chan struct{}) {
	defer close(done)
	t := time.NewTicker(refreshEvery)
	defer t.Stop()
	var changed <-chan events.Event
	if svc := m.services(); svc != nil && svc.Events != nil {
		sub := svc.Events.Subscribe(events.Filter{Types: portEvents}, 64)
		defer sub.Close()
		changed = sub.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-changed:
			if !ok {
				changed = nil
				continue
			}
			drain(changed)
			m.openChangedPorts(ctx)
			continue
		case <-t.C:
		}
		svc := m.services()
		if svc == nil || svc.Modules == nil {
			continue
		}
		servers, err := listServers(ctx, svc.Store)
		if err != nil || len(servers) == 0 {
			continue
		}
		for _, s := range servers {
			if !s.Deleted() {
				svc.Modules.Enqueue(s.ID, "the cluster reads its servers every minute")
			}
		}
		if list, _, err := Placement.List(ctx, svc.Store, store.Query{Limit: 1}); err == nil && len(list) > 0 {
			svc.Modules.Enqueue(list[0].ID, "the cluster reads its servers every minute")
		}
		m.renewHub(ctx)
		m.watchStandbys(ctx)
		m.pruneEdges(ctx)
		m.followLook(ctx)
		m.openPorts(ctx, servers)
		m.shipPanel(ctx)
		m.collectSnapshots(ctx, servers)
	}
}

// collectSnapshots deletes, once a day, the snapshots on the cluster's
// servers that nothing keeps any more, as the pipeline does on the panel's
// own server, and there as well those of copies that were cut off.
func (m *Module) collectSnapshots(ctx context.Context, servers []*store.Object[ServerSpec, ServerStatus]) {
	svc := m.services()
	collector, ok := svc.Pipeline.(interface {
		CollectServerSnapshots(ctx context.Context, server store.ID) (int, error)
	})
	if !ok || time.Since(m.collected) < changeset.SnapshotCollection {
		return
	}
	m.collected = time.Now()
	drop := func(server store.ID, name string) {
		if n, err := m.dropCutOff(ctx, server, m.collected); err != nil && svc.Log != nil {
			svc.Log.Warn("looking for snapshots of copies that were cut off", "server", name, "error", err)
		} else if n > 0 && svc.Log != nil {
			svc.Log.Info("deleted snapshots of copies that were cut off", "server", name, "count", n)
		}
	}
	drop("", "the panel's own")
	for _, s := range servers {
		if s.Deleted() || s.Status.JoinedAt == nil {
			continue
		}
		if on, _ := m.online(s.ID); !on {
			continue
		}
		if n, err := collector.CollectServerSnapshots(ctx, s.ID); err != nil && svc.Log != nil {
			svc.Log.Warn("looking for snapshots nothing keeps", "server", s.Spec.Name, "error", err)
		} else if n > 0 && svc.Log != nil {
			svc.Log.Info("deleted snapshots nothing keeps any more", "server", s.Spec.Name, "count", n)
		}
		drop(s.ID, s.Spec.Name)
	}
}

// Stop implements modules.Stopper: the hub stops, which disconnects the
// servers' agents until it runs again.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel, done := m.watch, m.done
	m.watch, m.done = nil, nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	m.stopHub()
	m.closeEdges()
	return nil
}

// HealthChecks implements modules.HealthProvider: while the cluster has
// servers, the hub must listen and every joined server must be connected,
// and standbys must keep up.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "hub", Check: func(ctx context.Context, svc *modules.Services) error {
			if svc == nil || svc.Store == nil {
				return nil
			}
			servers, err := listServers(ctx, svc.Store)
			if err != nil || len(servers) == 0 {
				return err
			}
			if h, _ := m.running(); h == nil {
				if err := m.hubError(); err != nil {
					return ErrHubUnavailable.Wrap(err, "reason", err.Error())
				}
				return ErrHubUnavailable.New("reason", "it hasn't started")
			}
			return nil
		}},
		{Name: "servers", Check: func(ctx context.Context, svc *modules.Services) error {
			if svc == nil || svc.Store == nil {
				return nil
			}
			servers, err := listServers(ctx, svc.Store)
			if err != nil {
				return err
			}
			var down []error
			for _, s := range servers {
				if s.Deleted() || s.Status.JoinedAt == nil {
					continue
				}
				if ok, _ := m.online(s.ID); !ok {
					down = append(down, ErrServerOffline.New("server", s.Spec.Name))
				}
			}
			return errors.Join(down...)
		}},
		{Name: "standby", Check: m.standbysBehind},
	}
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventJoined, Severity: events.SeverityNotice, Data: JoinedData{},
			Description: "A server joined the cluster with its join token; its agent connects to the panel from now on."},
		{Name: EventOnline, Severity: events.SeverityInfo, Data: ServerData{},
			Description: "A server of the cluster answers again, or for the first time since it joined.", Ends: []string{EventOffline}},
		{Name: EventOffline, Severity: events.SeverityWarning, Data: ServerData{},
			Description: "A server of the cluster stopped answering: its agent isn't connected to the panel."},
		{Name: EventUpgraded, Severity: events.SeverityNotice, Data: UpgradedData{},
			Description: "A server of the cluster runs the panel's Racksail release after an upgrade."},
		{Name: EventMoved, Severity: events.SeverityInfo, Data: MovedData{},
			Description: "A resource runs on another server of the cluster now."},
		{Name: EventMoveCopied, Severity: events.SeverityInfo, Data: MoveData{},
			Description: "A moving account's files were copied to its new server."},
		{Name: EventMoveCutOver, Severity: events.SeverityNotice, Data: MoveData{},
			Description: "A moving account runs on its new server, and its DNS records point there."},
		{Name: EventMoveFinished, Severity: events.SeverityInfo, Data: MoveData{},
			Description: "A moved account's old copy was removed from the server it left."},
		{Name: EventMoveFailed, Severity: events.SeverityError, Data: MoveData{},
			Description: "Copying or cutting over a moving account failed; it keeps running where it was."},
		{Name: EventStandbyCopied, Severity: events.SeverityInfo, Data: StandbyData{},
			Description: "A copy of a server went to its standby."},
		{Name: EventStandbyFailedOver, Severity: events.SeverityWarning, Data: StandbyData{},
			Description: "A standby took over from its primary: the primary's accounts and databases run on the standby."},
		{Name: EventStandbyFailedBack, Severity: events.SeverityNotice, Data: StandbyData{},
			Description: "A pair's accounts and databases run on their primary again.", Ends: []string{EventStandbyFailedOver}},
		{Name: EventStandbyFailed, Severity: events.SeverityError, Data: StandbyData{},
			Description: "A copy to a standby, a failover or a failback failed."},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Server.Name(), Description: "A server of the cluster. Adding one gives it a one-time join token, shown once; " +
			"on the new server, racksail agent join HUB TOKEN --fingerprint FP connects its agent to the panel over mutual TLS. " +
			"Roles say what it may run, labels pick it out for placement, and drain keeps new accounts off it.",
			Examples: []string{"Add a server called web-2 with the web and dns roles", "Drain web-1 so new accounts go elsewhere", "Which servers of the cluster are offline?"}},
		{Kind: Server.Name(), Action: "upgrade", Description: "Installs the panel's Racksail release on a server, which restarts its agent. " +
			"Upgrade the panel first, then the servers one at a time; a server one minor release behind still works meanwhile.",
			Examples: []string{"Upgrade web-2 to the panel's release"}},
		{Kind: Move.Name(), Description: "Moves an account to another server while it keeps running: its files are copied as often as asked with its DNS TTLs kept short, " +
			"the cutover action copies them a last time, runs it on the new server and points its records there, and finish removes the old copy once nobody reaches it. " +
			"The new server's edge serves its sites and apps from the cutover on; one with an app behind the panel's sign-in moves only to the panel's own server. " +
			"On another server than the panel's own, an account goes without what runs on the panel's server alone, which the placement ranking's panelOnly lists: ClamAV's scans, Adminer, the builder's runtimes and the local mail command.",
			Examples: []string{"Move the account acme to web-2", "Cut the acme move over", "Which account moves are waiting for their cutover?"}},
		{Kind: Standby.Name(), Description: "Keeps a warm copy of a server on another with Btrfs send and receive and database dumps every few minutes. " +
			"failover runs the primary's accounts on the standby from the last copy, or from one it makes first with copyFirst for a planned failover, and moves their traffic by DNS or a failover address; failback returns them. " +
			"A pair set to fail over on its own waits while its standby still reaches the primary's sites.",
			Examples: []string{"Keep web-2 as a standby of web-1", "Fail web-1 over to its standby", "When did web-1's standby last get a copy?"}},
		{Kind: PanelStandby.Name(), Description: "Keeps a server ready to become the panel: Litestream streams the panel's database to it. " +
			"If the panel's server is lost, run sudo racksail agent promote on the standby.",
			Examples: []string{"Keep a standby panel on web-2"}},
		{Kind: PanelStandby.Name(), Action: "ship", Description: "Sends the panel's replica and secrets to the standby panel's server now rather than within the minute, " +
			"as just before taking the panel's server down, so a promote right after misses little.",
			Examples: []string{"Ship the panel's replica to the standby now"}},
		{Kind: Placement.Name(), Description: "How new accounts are spread over the cluster: balanced puts each on the server with the most room, " +
			"packed fills servers one at a time; servers short of free memory or disk, drained, offline or too far behind the panel's release are passed over. " +
			"An account placed on another server than the panel's own goes without what runs on the panel's server alone, which the ranking's panelOnly lists: ClamAV's scans, Adminer, the builder's runtimes and the local mail command.",
			Examples: []string{"Keep accounts off the panel's own server", "Only place accounts on servers labelled region=eu"}},
	}
}

// publishAbout records one of the module's events about a resource.
func (m *Module) publishAbout(ctx context.Context, t string, subject store.ID, kind string, scope store.Scope, message string, data any) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	sev := events.SeverityInfo
	for _, et := range m.Events() {
		if et.Name == t {
			sev = et.Severity
		}
	}
	e := events.Event{Type: t, Severity: sev, Subject: subject, Kind: kind, Scope: scope, Actor: auth.System("cluster"), Message: message, Data: raw}
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing an event", "type", t, "error", err)
	}
}

// publish records one of the module's events about a server.
func (m *Module) publish(ctx context.Context, t string, s *store.Object[ServerSpec, ServerStatus], message string, data any) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	sev := events.SeverityInfo
	switch t {
	case EventOffline:
		sev = events.SeverityWarning
	case EventJoined, EventUpgraded:
		sev = events.SeverityNotice
	}
	e := events.Event{Type: t, Severity: sev, Subject: s.ID, Kind: Server.Name(), Scope: s.Scope, Actor: auth.System("cluster"), Message: message, Data: raw}
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing an event", "type", t, "error", err)
	}
}
