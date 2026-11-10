package cluster

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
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
	// listen, when set, is where the hub listens instead of the hub port
	// on the panel's address; tests use it.
	listen string
	// upgrading keeps two upgrades of one server from running at once.
	upgrading sync.Map
	// watch stops the loop that has the servers read again now and then,
	// and done closes when it has stopped.
	watch context.CancelFunc
	done  chan struct{}
}

// refreshEvery is how often each server's health and capacity are read.
const refreshEvery = time.Minute

// New returns the module.
func New() *Module { return &Module{Base: modules.NewBase(manifest)} }

func init() {
	modules.Register(registered)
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
	return []reconcile.Reconciler{
		reconcile.Typed(Server, &serverReconciler{m: m}),
		reconcile.Typed(Placement, &placementReconciler{m: m}),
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
// the cluster by hand must go where it can run, and a server that still
// hosts accounts can't be removed.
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
	}
	for _, op := range []string{"create", "update", "delete"} {
		regs = append(regs, hooks.Registration{
			Point: hooks.KindPoint(Server.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
			Failure: hooks.Block, Deadline: 5 * time.Second, OnModify: m.serverOpenings,
		})
	}
	return regs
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
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var changes []changeset.Change
		var spec ServerSpec
		if ch.Op == changeset.OpDelete || len(ch.After) == 0 {
			changes, err = fw.Close(ctx, rd, ch.ID)
		} else if err = json.Unmarshal(ch.After, &spec); err == nil {
			changes, err = fw.Open(ctx, rd, capabilities.OpeningsRequest{
				Owner: capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}, Openings: openingsFor(spec),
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

// openingsFor is what the panel's firewall lets in from a server.
func openingsFor(spec ServerSpec) []capabilities.FirewallOpening {
	hubOpening := capabilities.FirewallOpening{Name: "hub", Protocol: "tcp", Port: agent.DefaultHubPort,
		Description: "The cluster's hub, for the server " + spec.Name}
	a, err := netip.ParseAddr(spec.Address)
	if err != nil {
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
// actions would go to a server that isn't there.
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
	if err != nil || n == 0 {
		return err
	}
	name := string(ch.ID)
	if s, err := Server.Get(ctx, rd, ch.ID); err == nil {
		name = s.Spec.Name
	}
	return ErrServerHosts.New("server", name, "count", n, "example", example)
}

// placedOn counts the resources of every kind placed on a server, and
// names one of them for the message.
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
				if r.Deleted() || r.Server != server {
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
// them, which say where the next account goes.
func (m *Module) refresh(ctx context.Context, done chan struct{}) {
	defer close(done)
	t := time.NewTicker(refreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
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
	return nil
}

// HealthChecks implements modules.HealthProvider: while the cluster has
// servers, the hub must listen and every joined server must be connected.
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
	}
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventJoined, Severity: events.SeverityNotice, Data: JoinedData{},
			Description: "A server joined the cluster with its join token; its agent connects to the panel from now on."},
		{Name: EventOnline, Severity: events.SeverityInfo, Data: ServerData{},
			Description: "A server of the cluster answers again, or for the first time since it joined."},
		{Name: EventOffline, Severity: events.SeverityWarning, Data: ServerData{},
			Description: "A server of the cluster stopped answering: its agent isn't connected to the panel."},
		{Name: EventUpgraded, Severity: events.SeverityNotice, Data: UpgradedData{},
			Description: "A server of the cluster runs the panel's Racksail release after an upgrade."},
		{Name: EventMoved, Severity: events.SeverityInfo, Data: MovedData{},
			Description: "A resource runs on another server of the cluster now."},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Server.Name(), Description: "A server of the cluster. Adding one gives it a one-time join token, shown once; " +
			"on the new server, racksail agent join HUB TOKEN --fingerprint FP connects its agent to the panel over mutual TLS. " +
			"Roles say what it may run, labels pick it out for placement, and drain keeps new accounts off it.",
			Examples: []string{"Add a server called web-2 with the web and mail roles", "Drain web-1 so new accounts go elsewhere", "Which servers of the cluster are offline?"}},
		{Kind: Server.Name(), Action: "upgrade", Description: "Installs the panel's Racksail release on a server, which restarts its agent. " +
			"Upgrade the panel first, then the servers one at a time; a server one minor release behind still works meanwhile.",
			Examples: []string{"Upgrade web-2 to the panel's release"}},
		{Kind: Placement.Name(), Description: "How new accounts are spread over the cluster: balanced puts each on the server with the most room, " +
			"packed fills servers one at a time; servers short of free memory or disk, drained, offline or too far behind the panel's release are passed over.",
			Examples: []string{"Keep accounts off the panel's own server", "Only place accounts on servers labelled region=eu"}},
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
