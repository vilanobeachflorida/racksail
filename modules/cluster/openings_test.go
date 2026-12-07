package cluster

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// secondaryStandIn stands in for the DNS module's secondaries.
var secondaryStandIn = store.Define[secondaryStandInSpec, store.Status](store.KindInfo{
	Name: secondaryKind, Prefix: "tsecondary", Scope: store.ScopeServer,
	Title: "Secondary", Plural: "secondaries", Description: "A DNS secondary, for the cluster's tests.",
})

type secondaryStandInSpec struct {
	Title     string   `json:"title"`
	Addresses []string `json:"addresses"`
}

// secondaryDNS stands in for the DNS module's records, keeping the
// secondaries the cluster asks for on the servers they are for.
type secondaryDNS struct {
	*capabilitiestest.DNS
	mu    sync.Mutex
	asked []capabilities.DNSSecondaryRequest
}

var _ capabilities.DNSSecondaries = (*secondaryDNS)(nil)

func (d *secondaryDNS) Secondary(ctx context.Context, rd store.Reader, req capabilities.DNSSecondaryRequest) ([]changeset.Change, error) {
	d.mu.Lock()
	d.asked = append(d.asked, req)
	d.mu.Unlock()
	spec := secondaryStandInSpec{Title: req.Title}
	for _, a := range req.Addresses {
		spec.Addresses = append(spec.Addresses, a.String())
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	owned, err := capabilities.OwnedBy(ctx, rd, secondaryKind, req.Owner.ID)
	if err != nil {
		return nil, err
	}
	if len(owned) > 0 {
		if string(owned[0].Spec) == string(raw) {
			return nil, nil
		}
		return []changeset.Change{{Op: changeset.OpUpdate, Kind: secondaryKind, ID: owned[0].ID, Spec: raw}}, nil
	}
	return []changeset.Change{{
		Op: changeset.OpCreate, Kind: secondaryKind, ID: store.NewID(secondaryStandIn.Info().Prefix), Scope: store.ServerScope(),
		Server: req.Server, Spec: raw, Labels: req.Owner.Labels(nil),
	}}, nil
}

func (d *secondaryDNS) DropSecondary(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return capabilities.ReleaseOwned(ctx, rd, owner, secondaryKind)
}

// last is the last secondary the cluster asked for.
func (d *secondaryDNS) last() (capabilities.DNSSecondaryRequest, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.asked) == 0 {
		return capabilities.DNSSecondaryRequest{}, false
	}
	return d.asked[len(d.asked)-1], true
}

// dnsServersModule takes the place of the DNS module: its records with
// the secondaries, and DNS's ports, which its manifest opens.
type dnsServersModule struct {
	modules.Base
	dns *secondaryDNS
}

func newDNSServersModule(dns *secondaryDNS) dnsServersModule {
	return dnsServersModule{Base: modules.NewBase([]byte(`id: dns
name: DNS
description: DNS secondaries, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
ports:
  - {port: 53, protocol: udp, description: DNS}
  - {port: 53, protocol: tcp, description: DNS and zone transfers}
capabilities: {provides: [dns.records]}
`)), dns: dns}
}

func (d dnsServersModule) Kinds() []store.Kind { return []store.Kind{secondaryStandIn} }

func (d dnsServersModule) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(secondaryStandIn, readyStandIn[secondaryStandInSpec]{})}
}

func (d dnsServersModule) Capabilities(svc *modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.DNS.Provide(d.dns)}
}

// openingStandIn stands in for the network module's openings of the
// firewall.
var openingStandIn = store.Define[openingStandInSpec, store.Status](store.KindInfo{
	Name: openingKind, Prefix: "tnetopen", Scope: store.ScopeServer,
	Title: "Opening", Plural: "openings", Description: "An opening of the firewall, for the cluster's tests.",
})

type openingStandInSpec struct {
	Owner store.ID `json:"owner"`
}

// openingsModule takes the place of the network module: its firewall and
// the resources of its openings.
type openingsModule struct{ modules.Base }

func newOpeningsModule() openingsModule {
	return openingsModule{modules.NewBase([]byte(`id: network
name: Network
description: Openings of the firewall, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: operations
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
capabilities: {provides: [network.firewall]}
`))}
}

func (openingsModule) Kinds() []store.Kind { return []store.Kind{openingStandIn} }

func (openingsModule) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(openingStandIn, readyStandIn[openingStandInSpec]{})}
}

func (openingsModule) Capabilities(svc *modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.Firewall.Provide(capabilitiestest.NewFirewall())}
}

// withRulesets applies Racksail's ruleset on the panel's server and web2,
// so both have the cluster's sets.
func withRulesets(t *testing.T, clients ...agent.Client) {
	t.Helper()
	for _, c := range clients {
		if _, err := agent.ApplyFirewall.Call(t.Context(), c, agent.ApplyFirewallInput{Ruleset: racksailRuleset(t)}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

// openElements are what a server's sets of what runs there hold, by set.
func openElements(t *testing.T, c agent.Client) string {
	t.Helper()
	var parts []string
	for _, set := range []string{system.ClusterOpenTCPSet, system.ClusterOpenUDPSet} {
		for _, v6 := range []bool{false, true} {
			if got := setElements(t, c, set, v6); len(got) > 0 {
				parts = append(parts, system.FirewallSet(set, v6).Set+": "+strings.Join(got, ", "))
			}
		}
	}
	return strings.Join(parts, "; ")
}

// A DNS secondary on a joined server with the dns role answers at the
// server's public addresses as well as at its address, which copies the
// zones, and that server opens DNS to everyone while it keeps one, in its
// own firewall and not the panel's.
func TestSecondaryAnswersEveryone(t *testing.T) {
	ctx := t.Context()
	dns := &secondaryDNS{DNS: capabilitiestest.NewDNS("example.com")}
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil, newDNSServersModule(dns))
	e.TurnOn(t, "dns")
	remote := agent.NewLocal(machine.Backend(), nil)
	withRulesets(t, e.Agent, remote)

	roles := func(spec ServerSpec) {
		t.Helper()
		s, err := Server.Get(ctx, e.Store, web2)
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: "Change web2", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Server.Name(), ID: web2, Revision: s.Revision, Spec: modulestest.JSON(t, spec),
		}}})
	}
	s, err := Server.Get(ctx, e.Store, web2)
	if err != nil {
		t.Fatal(err)
	}
	spec := s.Spec
	spec.Roles = append(spec.Roles, RoleDNS)
	spec.PublicAddresses = []string{"203.0.113.12", "2001:db8::12"}
	roles(spec)
	req, ok := dns.last()
	if !ok || req.Server != web2 {
		t.Fatalf("the secondary asked for = %+v, %v", req, ok)
	}
	if got := addrList(req.Addresses); got != "10.0.0.12, 203.0.113.12, 2001:db8::12" {
		t.Errorf("the secondary answers at %s", got)
	}
	secondaries, err := capabilities.OwnedBy(ctx, e.Store, secondaryKind, web2)
	if err != nil || len(secondaries) != 1 || secondaries[0].Server != web2 {
		t.Fatalf("web2's secondaries = %+v, %v", secondaries, err)
	}

	servers, err := listServers(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	m.openPorts(ctx, servers)
	want := "cluster_open_tcp_v4: 0.0.0.0/0 . 53; cluster_open_tcp_v6: ::/0 . 53; cluster_open_udp_v4: 0.0.0.0/0 . 53; cluster_open_udp_v6: ::/0 . 53"
	if got := openElements(t, remote); got != want {
		t.Errorf("web2 opens %q, want %q", got, want)
	}
	if got := openElements(t, e.Agent); got != "" {
		t.Errorf("the panel's server opens %q for web2's secondary", got)
	}

	// Without the role, web2 keeps no secondary and closes DNS again.
	s, err = Server.Get(ctx, e.Store, web2)
	if err != nil {
		t.Fatal(err)
	}
	spec = s.Spec
	spec.Roles = slices.DeleteFunc(slices.Clone(spec.Roles), func(r string) bool { return r == RoleDNS })
	roles(spec)
	if left, _ := capabilities.OwnedBy(ctx, e.Store, secondaryKind, web2); len(left) != 0 {
		t.Fatalf("web2 keeps %d secondaries without the role", len(left))
	}
	m.openPorts(ctx, servers)
	if got := openElements(t, remote); got != "" {
		t.Errorf("without a secondary web2 opens %q", got)
	}
}

// addrList writes addresses in their order.
func addrList(list []netip.Addr) string {
	var out []string
	for _, a := range list {
		out = append(out, a.String())
	}
	return strings.Join(out, ", ")
}

// What a resource placed on a joined server opens in the firewall, such
// as an app's ports, opens in that server's firewall, to the networks it
// names or to everyone, and not in the panel's own; what runs on the
// panel's server is the network module's to open there, and a forward,
// which only a machine on the panel's server has, isn't opened anywhere
// by the cluster. It closes again as soon as nothing opens it.
func TestOpeningsOpenWhereTheyRun(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil)
	remote := agent.NewLocal(machine.Backend(), nil)
	withRulesets(t, e.Agent, remote)
	fw, err := capabilities.Firewall.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere, here := e.Account(t), e.Account(t)
	if err := (&servers{m: m}).Moved(ctx, elsewhere.ID, web2); err != nil {
		t.Fatal(err)
	}
	pages := map[store.Scope]store.ID{}
	for _, scope := range []store.Scope{elsewhere, here} {
		id := store.NewID(pageKind.Info().Prefix)
		e.MustApply(t, changeset.Request{Title: "A page", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: pageKind.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, pageSpec{Name: "game"}),
		}}})
		pages[scope] = id
	}
	if r, err := e.Store.Get(ctx, pages[elsewhere]); err != nil || r.Server != web2 {
		t.Fatalf("the page of the account on web2 runs on %q, %v", r.Server, err)
	}
	open := func(scope store.Scope, openings ...capabilities.FirewallOpening) {
		t.Helper()
		if _, err := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{
			Owner: capabilities.Owner{ID: pages[scope], Kind: pageKind.Name(), Scope: scope}, Openings: openings,
		}); err != nil {
			t.Fatal(err)
		}
	}
	open(elsewhere,
		capabilities.FirewallOpening{Name: "game", Protocol: "tcp", Port: 25565, Description: "Game server"},
		capabilities.FirewallOpening{Name: "voice", Protocol: "udp", Port: 9987, ToPort: 9999, From: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}, Description: "Voice"},
		capabilities.FirewallOpening{Name: "console", Protocol: "tcp", Port: 2222, Forward: &capabilities.PortForward{Address: netip.MustParseAddr("10.64.0.5"), Port: 22}, Description: "Console"},
	)
	open(here, capabilities.FirewallOpening{Name: "game", Protocol: "tcp", Port: 25566, Description: "Game server"})

	servers, err := listServers(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	m.openPorts(ctx, servers)
	want := "cluster_open_tcp_v4: 0.0.0.0/0 . 25565; cluster_open_tcp_v6: ::/0 . 25565; cluster_open_udp_v4: 198.51.100.0/24 . 9987-9999"
	if got := openElements(t, remote); got != want {
		t.Errorf("web2 opens %q, want %q", got, want)
	}
	if got := openElements(t, e.Agent); got != "" {
		t.Errorf("the panel's server opens %q", got)
	}

	// Closing it closes it on web2 as soon as what opened it changes.
	if _, err := fw.Close(ctx, e.Store, pages[elsewhere]); err != nil {
		t.Fatal(err)
	}
	if err := e.Events.Publish(ctx, events.Event{Type: openingKind + ".deleted", Severity: events.SeverityInfo, Message: "An opening was closed."}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for openElements(t, remote) != "" {
		if time.Now().After(deadline) {
			t.Fatalf("web2 still opens %q", openElements(t, remote))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// edgePorts are what a joined server opens to everyone while its edge
// serves something there: HTTP, HTTPS and HTTP/3.
const edgePorts = "cluster_open_tcp_v4: 0.0.0.0/0 . 443, 0.0.0.0/0 . 80; cluster_open_tcp_v6: ::/0 . 443, ::/0 . 80; " +
	"cluster_open_udp_v4: 0.0.0.0/0 . 443; cluster_open_udp_v6: ::/0 . 443"

// A joined server opens HTTP, HTTPS and HTTP/3 to everyone while its edge
// serves something there, and the panel's own server's sets get nothing
// for it: an app's web interface, as the panel's publishing keeps it,
// whose openings belong to a publication that goes to the server its
// owner runs on, when it is made and when the owner moves; and a website,
// whose module's manifest opens the ports wherever sites run.
func TestEdgePortsOpenWhereTheEdgeServes(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwoOn(t, updates.Build().Version, modulestest.Options{
		Kinds: []store.Kind{publishing.PublicationKind, publishing.CertificateKind},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			pub := publishing.New(publishing.Options{Store: svc.Store, Capabilities: svc.Capabilities, Router: svc.Edge, Hostname: "panel.example.net"})
			svc.Publishing = pub
			return pub.Reconcilers()
		},
	}, nil, nil, web.New())
	e.TurnOn(t, "web")
	remote := agent.NewLocal(machine.Backend(), nil)
	withRulesets(t, e.Agent, remote)
	cluster := &servers{m: m}
	scope := e.Account(t)
	if err := cluster.Moved(ctx, scope.ID, web2); err != nil {
		t.Fatal(err)
	}
	opens := func(want string) {
		t.Helper()
		list, err := listServers(ctx, e.Store)
		if err != nil {
			t.Fatal(err)
		}
		m.openPorts(ctx, list)
		if got := openElements(t, remote); got != want {
			t.Errorf("web2 opens %q, want %q", got, want)
		}
		if got := openElements(t, e.Agent); got != "" {
			t.Errorf("the panel's server opens %q for web2", got)
		}
	}

	app := store.NewID(pageKind.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "An app", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: pageKind.Name(), ID: app, Scope: scope, Spec: modulestest.JSON(t, pageSpec{Name: "media"}),
	}}})
	edges, err := capabilities.Edge.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := edges.Publish(ctx, e.Store, capabilities.PublishRequest{
		Owner: capabilities.Owner{ID: app, Kind: pageKind.Name(), Scope: scope},
		Publications: []capabilities.EdgePublication{{
			Name: "web", Access: capabilities.EdgePublic, Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:8096"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Publish the app", Changes: plan.Changes})
	pubs, err := capabilities.OwnedBy(ctx, e.Store, publishing.PublicationKind.Name(), app)
	if err != nil || len(pubs) != 1 {
		t.Fatalf("the app has %d publications, %v", len(pubs), err)
	}
	if pubs[0].Server != web2 {
		t.Fatalf("the app's publication runs on %q, not on web2 with the app", pubs[0].Server)
	}
	if got := simOwners(machine); !slices.Contains(got, pubs[0].ID) {
		t.Errorf("web2's edge serves %v, not the app's publication", got)
	}
	opens(edgePorts)

	// On the panel's own server, whose network module opens the ports
	// there, the app takes its publication along, and web2 closes them.
	if err := cluster.Moved(ctx, app, ""); err != nil {
		t.Fatal(err)
	}
	moved, err := e.Store.Get(ctx, pubs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if moved.Server != "" {
		t.Errorf("the publication runs on %q once the app moved to the panel's server", moved.Server)
	}
	opens("")

	// A website on web2 opens them by its module's manifest.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: store.NewID(web.Site.Info().Prefix), Kind: web.Site.Name(), Scope: scope, Server: web2},
			Spec: modulestest.JSON(t, web.SiteSpec{
				Name: "blog", Domains: []web.SiteDomain{{Name: "blog.example.com"}}, Stack: web.StackStatic, Source: web.SiteSource{Type: web.SourceUpload},
			}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	opens(edgePorts)
}

// Once something that opens the firewall moves, its openings are
// reconciled again, so the panel's firewall leaves out what runs on
// another server now, or opens again what came back.
func TestFirewallFollowsMoves(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, newOpeningsModule())
	scope := e.Account(t)
	page := store.NewID(pageKind.Info().Prefix)
	var openings []store.ID
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		if err := tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: page, Kind: pageKind.Name(), Scope: scope, Server: web2}, Spec: modulestest.JSON(t, pageSpec{Name: "game"})}); err != nil {
			return err
		}
		for _, owner := range []store.ID{scope.ID, page} {
			id := store.NewID(openingStandIn.Info().Prefix)
			openings = append(openings, id)
			if err := tx.Create(ctx, &store.Resource{
				Meta: store.Meta{ID: id, Kind: openingKind, Scope: store.ServerScope(), Labels: map[string]string{capabilities.OwnerLabel: string(owner)}},
				Spec: modulestest.JSON(t, openingStandInSpec{Owner: owner}),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var moved []*store.Resource
	for _, id := range []store.ID{scope.ID, page} {
		r, err := e.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		moved = append(moved, r)
	}
	var got []store.ID
	for _, r := range m.reconnecting(ctx, moved) {
		got = append(got, r.id)
	}
	slices.Sort(got)
	slices.Sort(openings)
	if !slices.Equal(got, openings) {
		t.Errorf("after moving, %v are reconciled again, want the openings %v", got, openings)
	}
}
