package network

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// pending is the network change waiting to be kept, or nil.
func pending(t *testing.T, e *modulestest.Env) *agent.NetworkChange {
	t.Helper()
	st, err := agent.GetNetworkChange.Call(context.Background(), e.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return st.Pending
}

// keep keeps the change waiting, as the panel's confirm operation does.
func keep(t *testing.T, e *modulestest.Env, m *Module) {
	t.Helper()
	quiet(t, e)
	p := pending(t, e)
	if p == nil {
		t.Fatal("no network change waits to be kept")
	}
	if _, err := agent.ConfirmNetworkConfig.Call(context.Background(), e.Agent, agent.ConfirmNetworkInput{Token: p.Token}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	m.recordOutcome(context.Background(), changeEnded{How: endKept, Fingerprint: p.Fingerprint, At: time.Now()})
	e.Settle(t)
}

// goBack has the change waiting go back, as the agent does once nobody
// keeps it in time or someone undoes it, and records how it ended, as the
// panel does when the agent reports it. By then the reconciles that
// applied the change have long finished: one still running as it goes
// back would apply it again, on a countdown of its own, before the panel
// hears that it went back.
func goBack(t *testing.T, e *modulestest.Env, m *Module, p *agent.NetworkChange, how changeEnd) {
	t.Helper()
	quiet(t, e)
	ctx := context.Background()
	if _, err := agent.RollBackNetworkConfig.Call(ctx, e.Agent, agent.RollBackNetworkInput{Token: p.Token}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	m.recordOutcome(ctx, changeEnded{How: how, Fingerprint: p.Fingerprint, At: time.Now()})
}

// quiet waits until the reconcile queue has had nothing to do for a
// moment. Settle waits for jobs only, while what a change set or an
// outcome queues is reconciled in the background. A test that stands in
// for the agent, keeping a change or going back and then recording the
// outcome, waits for quiet first: a reconcile between the two would apply
// the change again, with a countdown of its own, as only the outcome says
// not to. A reconcile the queue has taken may still wait for its turn
// while none runs, so a single look could miss it.
func quiet(t *testing.T, e *modulestest.Env) {
	t.Helper()
	e.Settle(t)
	ran, since := int64(-1), time.Now()
	waitFor(t, "the reconciles to finish", func() bool {
		st := e.Runner.Stats()
		if st.Queued > 0 || st.Running > 0 || st.Reconciles != ran {
			ran, since = st.Reconciles, time.Now()
			return false
		}
		return time.Since(since) >= 200*time.Millisecond
	})
}

func addressOf(t *testing.T, e *modulestest.Env, ip string) *store.Object[AddressSpec, AddressStatus] {
	t.Helper()
	list, err := listAll(context.Background(), e.Store, Address)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Spec.Address == ip {
			return a
		}
	}
	t.Fatalf("no address %s", ip)
	return nil
}

func settingsOf(t *testing.T, e *modulestest.Env) *store.Object[SettingsSpec, SettingsStatus] {
	t.Helper()
	s, err := singleton(context.Background(), e.Store, Settings)
	if err != nil || s == nil {
		t.Fatalf("settings = %v, %v", s, err)
	}
	return s
}

func firewallOf(t *testing.T, e *modulestest.Env) *store.Object[FirewallSpec, FirewallStatus] {
	t.Helper()
	fw, err := singleton(context.Background(), e.Store, Firewall)
	if err != nil || fw == nil {
		t.Fatalf("firewall = %v, %v", fw, err)
	}
	return fw
}

// takeOver has Racksail configure enp1s0 with the addresses and routes it
// has, plus another address, by the change set it returns.
func takeOver(t *testing.T, e *modulestest.Env) *changeset.ChangeSet {
	t.Helper()
	shared4, shared6 := addressOf(t, e, "203.0.113.10"), addressOf(t, e, "2001:db8::10")
	update := func(a *store.Object[AddressSpec, AddressStatus]) changeset.Change {
		s := a.Spec
		s.External = false
		return changeset.Change{Op: changeset.OpUpdate, Kind: Address.Name(), ID: a.ID, Spec: spec(t, s)}
	}
	return e.MustApply(t, changeset.Request{Title: "Configure enp1s0", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(), Spec: spec(t, InterfaceSpec{Name: "enp1s0", Type: TypeEthernet})},
		update(shared4), update(shared6),
		{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{Address: "203.0.113.20", Prefix: 24, Interface: "enp1s0", Role: capabilities.AddressDedicated})},
		{Op: changeset.OpCreate, Kind: Route.Name(), Scope: store.ServerScope(), Spec: spec(t, RouteSpec{Gateway: "203.0.113.1", Interface: "enp1s0"})},
		{Op: changeset.OpCreate, Kind: Route.Name(), Scope: store.ServerScope(), Spec: spec(t, RouteSpec{Gateway: "fe80::1", Interface: "enp1s0"})},
	}})
}

func TestANetworkChangeWaitsToBeKept(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	sub := e.Events.Subscribe(events.Filter{Types: []string{EventChangePending}}, 8)
	defer sub.Close()

	takeOver(t, e)
	p := pending(t, e)
	if p == nil || time.Until(p.Deadline) > ConfirmSeconds*time.Second || time.Until(p.Deadline) < 30*time.Second {
		t.Fatalf("pending = %+v", p)
	}
	select {
	case ev := <-sub.C:
		var d PendingData
		if json.Unmarshal(ev.Data, &d) != nil || !d.Deadline.Equal(p.Deadline) {
			t.Errorf("event data = %s", ev.Data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no network.change.pending event")
	}
	ifaces, _ := e.Machine.Backend().Network.Interfaces(ctx)
	var enp system.Interface
	for _, i := range ifaces {
		if i.Name == "enp1s0" {
			enp = i
		}
	}
	if !slices.ContainsFunc(enp.Addresses, func(a system.Address) bool { return a.CIDR == "203.0.113.20/24" }) || !strings.Contains(enp.NetworkFile, "50-racksail-enp1s0") {
		t.Errorf("enp1s0 = %+v", enp)
	}
	if a := addressOf(t, e, "203.0.113.20"); !a.Status.Present || a.Status.Phase != store.PhaseReady {
		t.Errorf("the new address's status = %+v", a.Status)
	}

	keep(t, e, m)
	if pending(t, e) != nil {
		t.Fatal("still waiting after it was kept")
	}
	want, err := m.desiredFingerprint(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	if st := settingsOf(t, e).Status; st.Confirmed != want || st.RolledBack != "" {
		t.Errorf("settings status = %+v, want confirmed %s", st, want)
	}
	// Putting the kept configuration back, as the resync does after someone
	// edited the files, doesn't wait to be kept again.
	if err := e.Machine.Backend().Network.ApplyConfig(ctx, map[string][]byte{}); err != nil {
		t.Fatal(err)
	}
	e.Runner.Enqueue(addressOf(t, e, "203.0.113.20").ID, "test")
	waitFor(t, "the files to come back", func() bool {
		cfg, _ := e.Machine.Backend().Network.Config(ctx)
		return len(cfg) > 0
	})
	e.Settle(t)
	if p := pending(t, e); p != nil {
		t.Errorf("putting back a kept configuration waits to be kept: %+v", p)
	}
}

func TestAChangeMadeWhileAnotherWaitsGetsACountdownOfItsOwn(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	takeOver(t, e)
	first := pending(t, e)
	if first == nil || first.Fingerprint == "" {
		t.Fatalf("pending = %+v", first)
	}
	routed := func() bool {
		cfg, _ := e.Machine.Backend().Network.Config(ctx)
		for _, data := range cfg {
			if strings.Contains(string(data), "198.51.100.0/24") {
				return true
			}
		}
		return false
	}
	// A route added meanwhile waits for it rather than failing.
	e.MustApply(t, changeset.Request{Title: "Add a route", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Route.Name(), Scope: store.ServerScope(),
		Spec: spec(t, RouteSpec{Destination: "198.51.100.0/24", Gateway: "203.0.113.254", Interface: "enp1s0"}),
	}}})
	route := func() *store.Object[RouteSpec, RouteStatus] {
		list, err := listAll(ctx, e.Store, Route)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list {
			if r.Spec.Destination == "198.51.100.0/24" {
				return r
			}
		}
		t.Fatal("no route")
		return nil
	}
	waitFor(t, "the route to wait", func() bool {
		st := route().Status
		return st.Phase == store.PhasePending && st.Code == ErrChangeWaits.Code
	})
	if p := pending(t, e); p == nil || p.Token != first.Token {
		t.Fatalf("pending = %+v", p)
	}
	if routed() {
		t.Fatal("the route was applied while another change waited")
	}

	// Keeping the first change keeps what it applied, and the route is
	// applied after it with a countdown of its own.
	keep(t, e, m)
	var second *agent.NetworkChange
	waitFor(t, "the route to wait to be kept", func() bool {
		second = pending(t, e)
		return second != nil && second.Token != first.Token
	})
	if !routed() || second.Fingerprint == first.Fingerprint {
		t.Fatalf("second = %+v, routed %v", second, routed())
	}
	if st := settingsOf(t, e).Status; st.Confirmed != first.Fingerprint {
		t.Errorf("confirmed = %s, want what the first change applied, %s", st.Confirmed, first.Fingerprint)
	}

	// Nobody keeps it, so it goes back, taking the route with it, and the
	// first change stays. Nothing applies it again on its own. The route
	// was applied by the first of the reconciles keeping the first change
	// queued, so the others are waited for before it goes back.
	goBack(t, e, m, second, endTimedOut)
	e.Settle(t)
	if routed() || pending(t, e) != nil {
		t.Fatalf("after the rollback: routed %v, pending %+v", routed(), pending(t, e))
	}
	if cfg, _ := e.Machine.Backend().Network.Config(ctx); len(cfg) == 0 {
		t.Error("the first change went back too")
	}
	// A late report that the first change was kept changes nothing.
	m.recordOutcome(ctx, changeEnded{How: endKept, Fingerprint: first.Fingerprint, At: time.Now().Add(-time.Minute)})
	e.Settle(t)
	st := settingsOf(t, e).Status
	if st.Confirmed != first.Fingerprint || st.RolledBack != second.Fingerprint {
		t.Errorf("settings status = %+v", st)
	}
	if routed() || pending(t, e) != nil {
		t.Error("the route was applied again on its own")
	}
	waitFor(t, "the route to say it was rolled back", func() bool {
		st := route().Status
		return st.Phase == store.PhasePending && st.Code == ErrRolledBack.Code
	})
}

// A bridge nothing is bridged into doesn't wait for another change to be
// kept, even when it comes with a change that does, so the VMs and
// containers that need it have it at once.
func TestBridgesDontWaitForAnotherChange(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	takeOver(t, e)
	first := pending(t, e)
	if first == nil {
		t.Fatal("nothing waits to be kept")
	}
	e.MustApply(t, changeset.Request{Title: "A route and a bridge", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Route.Name(), Scope: store.ServerScope(),
			Spec: spec(t, RouteSpec{Destination: "198.51.100.0/24", Gateway: "203.0.113.254", Interface: "enp1s0"})},
		{Op: changeset.OpCreate, Kind: Bridge.Name(), Scope: store.ServerScope(),
			Spec: spec(t, BridgeSpec{Name: "rsbr4", Mode: capabilities.BridgeNAT, Subnets: []string{"10.64.4.0/24"}})},
	}})
	e.Settle(t)
	cfg, err := e.Machine.Backend().Network.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg["50-racksail-rsbr4.netdev"]; !ok {
		t.Errorf("the bridge waited for the other change: %v", slices.Sorted(maps.Keys(cfg)))
	}
	for name, data := range cfg {
		if strings.Contains(string(data), "198.51.100.0/24") {
			t.Errorf("the route was applied while another change waited, in %s", name)
		}
	}
	if p := pending(t, e); p == nil || p.Token != first.Token {
		t.Errorf("pending = %+v, want the first change still waiting", p)
	}
	list, _ := listAll(ctx, e.Store, Route)
	for _, r := range list {
		if r.Spec.Destination == "198.51.100.0/24" && r.Status.Code != ErrChangeWaits.Code {
			t.Errorf("the route = %+v", r.Status)
		}
	}
}

// executor runs steps through the agent, as the reconcile runner does.
type executor struct{ agent agent.Client }

func (x executor) Run(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
	return agent.Execute(ctx, x.agent, steps, agent.CallOptions{}, nil)
}

// A reconcile planned before a change was committed applies the
// configuration as it is when the reconcile applies it, so it doesn't take
// the change back: an address planned before a VM's bridge was added, as
// keeping a change has every address reconciled, leaves the bridge.
func TestAReconcilePlannedBeforeAChangeDoesntTakeItBack(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	takeOver(t, e)
	keep(t, e, m)
	quiet(t, e)
	a := addressOf(t, e, "203.0.113.20")
	r := addressReconciler{m}
	plan, err := r.Plan(ctx, a, reconcile.Request{Read: e.Store})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "A VM's bridge", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Bridge.Name(), Scope: store.ServerScope(),
		Spec: spec(t, BridgeSpec{Name: "rsbr4", Mode: capabilities.BridgeNAT, Subnets: []string{"10.64.4.0/24"}}),
	}}})
	bridged := func() bool {
		cfg, _ := e.Machine.Backend().Network.Config(ctx)
		_, ok := cfg["50-racksail-rsbr4.netdev"]
		return ok
	}
	if !bridged() {
		t.Fatal("the bridge wasn't applied")
	}
	if _, err := r.Apply(ctx, a, plan, executor{e.Agent}); err != nil {
		t.Fatal(err)
	}
	if !bridged() {
		cfg, _ := e.Machine.Backend().Network.Config(ctx)
		t.Errorf("the address took the bridge away: %v", slices.Sorted(maps.Keys(cfg)))
	}
	if p := pending(t, e); p != nil {
		t.Errorf("pending = %+v", p)
	}
}

func TestARolledBackChangeIsntTriedAgainUntilAskedFor(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	// An address recorded elsewhere, which no change touches.
	e.MustApply(t, changeset.Request{Title: "Record an address", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(),
		Spec: spec(t, AddressSpec{Address: "192.0.2.5", Prefix: 24, Interface: "enp9s0", External: true, Role: capabilities.AddressReserved}),
	}}})
	takeOver(t, e)
	quiet(t, e)
	p := pending(t, e)
	if p == nil {
		t.Fatal("nothing waits")
	}
	// Someone undoes it from the countdown.
	goBack(t, e, m, p, endUndone)
	e.Settle(t)
	if cfg, _ := e.Machine.Backend().Network.Config(ctx); len(cfg) != 0 {
		t.Fatalf("the files are still there: %v", cfg)
	}
	st := settingsOf(t, e).Status
	if st.RolledBack == "" || st.RolledBackAt == nil || !st.Undone {
		t.Fatalf("settings status = %+v", st)
	}
	// The resources say so, waiting rather than failing, and nothing is
	// applied again on its own.
	waitFor(t, "the address to say it was undone", func() bool {
		a := addressOf(t, e, "203.0.113.20")
		return a.Status.Phase == store.PhasePending && a.Status.Code == ErrWentBack.Code
	})
	if a := addressOf(t, e, "192.0.2.5"); a.Status.Phase != store.PhaseReady {
		t.Errorf("an address the change didn't touch = %+v", a.Status)
	}
	if pending(t, e) != nil {
		t.Error("the undone change was applied again on its own")
	}
	items, err := m.attention(ctx, e.Services, time.Now())
	if err != nil || !slices.ContainsFunc(items, func(i inbox.Item) bool { return i.Code == InboxWentBack }) {
		t.Errorf("inbox = %+v, %v", items, err)
	}
	// The agent's report of going back, which follows, isn't taken for the
	// change running out of time.
	m.recordOutcome(ctx, changeEnded{How: endTimedOut, Fingerprint: p.Fingerprint, At: time.Now()})
	if !settingsOf(t, e).Status.Undone {
		t.Error("an undo was recorded as running out of time")
	}

	// Applying it again puts it on probation again.
	s := settingsOf(t, e)
	e.MustApply(t, changeset.Request{Title: "Apply again", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Settings.Name(), ID: s.ID, Action: ActionApplyAgain}}})
	if pending(t, e) == nil {
		t.Fatal("applying again doesn't wait to be kept")
	}
	if settingsOf(t, e).Status.RolledBack != "" {
		t.Error("the configuration still counts as rolled back")
	}
	keep(t, e, m)
	waitFor(t, "the address to be ready", func() bool { return addressOf(t, e, "203.0.113.20").Status.Phase == store.PhaseReady })

	// A change nobody keeps in time goes back, and once it is undone the
	// inbox has nothing more to say about it.
	a := addressOf(t, e, "203.0.113.20")
	next := a.Spec
	next.Prefix = 25
	cs := e.MustApply(t, changeset.Request{Title: "Narrow it", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Address.Name(), ID: a.ID, Spec: spec(t, next)}}})
	quiet(t, e)
	p = pending(t, e)
	if p == nil {
		t.Fatal("nothing waits")
	}
	goBack(t, e, m, p, endTimedOut)
	e.Settle(t)
	waitFor(t, "the address to say it was rolled back", func() bool {
		a := addressOf(t, e, "203.0.113.20")
		return a.Status.Phase == store.PhasePending && a.Status.Code == ErrRolledBack.Code
	})
	items, _ = m.attention(ctx, e.Services, time.Now())
	if !slices.ContainsFunc(items, func(i inbox.Item) bool { return i.Code == InboxRolledBack }) {
		t.Errorf("inbox after the rollback = %+v", items)
	}
	undo, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: cs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	waitFor(t, "the rollback to be forgotten", func() bool { return settingsOf(t, e).Status.RolledBack == "" })
	items, _ = m.attention(ctx, e.Services, time.Now())
	if slices.ContainsFunc(items, func(i inbox.Item) bool { return i.Code == InboxRolledBack || i.Code == InboxWentBack }) {
		t.Errorf("the inbox still has the rollback after the change was undone: %+v", items)
	}
	if a := addressOf(t, e, "203.0.113.20"); a.Status.Phase != store.PhaseReady {
		t.Errorf("after undoing the change, the address = %+v", a.Status)
	}
}

func TestHostname(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	s := settingsOf(t, e)
	next := s.Spec
	next.Hostname, next.Domain = "web1", "example.com"
	e.MustApply(t, changeset.Request{Title: "Rename", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Settings.Name(), ID: s.ID, Spec: spec(t, next)}}})
	if name, _ := e.Machine.Backend().Network.Hostname(ctx); name != "web1" {
		t.Errorf("hostname = %q", name)
	}
	hosts, err := e.Machine.Backend().Files.ReadFile(ctx, system.HostsFile, 1<<20)
	if err != nil || !strings.Contains(string(hosts), "127.0.1.1\tweb1.example.com web1\t"+system.HostsMarker) {
		t.Errorf("/etc/hosts = %q, %v", hosts, err)
	}
	if st := settingsOf(t, e).Status; st.FQDN != "web1.example.com" {
		t.Errorf("status = %+v", st)
	}
	bad := next
	bad.Domain = "not a domain"
	if _, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Settings.Name(), ID: s.ID, Spec: spec(t, bad)}}}); err == nil {
		t.Error("a bad domain was taken")
	}
}

func TestCountriesAreBlocked(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	fw := firewallOf(t, e)
	next := fw.Spec
	next.Countries = []string{"RU", "KP"}
	e.MustApply(t, changeset.Request{Title: "Block countries", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
	fw = firewallOf(t, e)
	if !slices.Equal(fw.Spec.Countries, []string{"RU", "KP"}) {
		t.Errorf("countries = %v", fw.Spec.Countries)
	}
	if fw.Status.Countries == nil || !slices.Equal(fw.Status.Countries.Missing, []string{"KP", "RU"}) {
		t.Errorf("before the lists were downloaded: %+v", fw.Status.Countries)
	}
	e.MustApply(t, changeset.Request{Title: "Refresh", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionRefreshCountries}}})
	v4, err := e.Machine.Backend().Firewall.Elements(ctx, system.FirewallSet("block_countries", false))
	if err != nil {
		t.Fatal(err)
	}
	var values []string
	for _, el := range v4 {
		values = append(values, el.Value)
	}
	want := []string{"198.19.0.0/22", "198.19.176.0/20", "198.19.192.0/21", "198.19.200.0/22"}
	if !slices.Equal(values, want) {
		t.Errorf("blocked IPv4 networks = %v, want %v", values, want)
	}
	v6, _ := e.Machine.Backend().Firewall.Elements(ctx, system.FirewallSet("block_countries", true))
	if len(v6) != 1 || v6[0].Value != "2001:db8:8000::/35" {
		t.Errorf("blocked IPv6 networks = %+v", v6)
	}
	// The firewall applied anew empties the set, and its reconcile fills it.
	e.Runner.Enqueue(fw.ID, "test")
	if err := e.Machine.Backend().Firewall.Apply(ctx, []byte("table inet racksail {\n\tset block_countries_v4 {\n\t\ttype ipv4_addr\n\t\tflags interval\n\t}\n\tset block_countries_v6 {\n\t\ttype ipv6_addr\n\t\tflags interval\n\t}\n}\n")); err != nil {
		t.Fatal(err)
	}
	e.Runner.Enqueue(fw.ID, "test")
	waitFor(t, "the countries to be blocked again", func() bool {
		v4, _ := e.Machine.Backend().Firewall.Elements(ctx, system.FirewallSet("block_countries", false))
		return len(v4) == 4
	})
	e.Settle(t)
	saved, err := e.Machine.Backend().Files.ReadFile(ctx, system.FirewallBootFile, 1<<20)
	if err != nil || !strings.Contains(string(saved), "198.19.176.0/20") {
		t.Errorf("the boot copy lacks the countries: %v", err)
	}
	waitFor(t, "the firewall's status to count them", func() bool {
		c := firewallOf(t, e).Status.Countries
		return c != nil && c.Blocked["RU"] == 4 && c.Blocked["KP"] == 1 && len(c.Missing) == 0
	})
}
