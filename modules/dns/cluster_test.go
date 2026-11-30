package dns

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// TestMovesKeepRecordsShortAndRepointThem lowers an account's TTLs while it
// moves, remembering each record's own, then points the records holding
// the old server's addresses at the new server's, public for public and
// private for private, and gives the TTLs back.
func TestMovesKeepRecordsShortAndRepointThem(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	a := e.Account(t)
	zc := zoneChange(t, a, ZoneSpec{Name: "shop.test"})
	e.MustApply(t, changeset.Request{Title: "Create the zone", Changes: []changeset.Change{
		zc,
		recordChange(t, a, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeA, Value: "203.0.113.10", TTL: 3600}),
		recordChange(t, a, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeAAAA, Value: "2001:db8::10"}),
		recordChange(t, a, RecordSpec{Zone: zc.ID, Name: "intranet", Type: TypeA, Value: "10.0.0.10", TTL: 120}),
		recordChange(t, a, RecordSpec{Zone: zc.ID, Name: "elsewhere", Type: TypeA, Value: "198.51.100.99", TTL: 7200}),
	}})
	recs := &records{m: m}
	byName := func() map[string]*store.Object[RecordSpec, RecordStatus] {
		t.Helper()
		out := map[string]*store.Object[RecordSpec, RecordStatus]{}
		list, err := zoneRecords(ctx, e.Store, zc.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list {
			out[r.Spec.Name] = r
		}
		return out
	}

	changes, err := recs.LowerTTLs(ctx, e.Store, a.ID, 300)
	if err != nil {
		t.Fatal(err)
	}
	// intranet's 120 is short already; the others are lowered.
	if len(changes) != 3 {
		t.Fatalf("lowering made %d changes, want 3: %+v", len(changes), changes)
	}
	e.MustApply(t, changeset.Request{Title: "Lower", Changes: changes})
	got := byName()
	if got["@"].Spec.TTL != 300 || got["@"].Labels[movedTTLLabel] != "3600" {
		t.Errorf("the apex: ttl %d, kept %q", got["@"].Spec.TTL, got["@"].Labels[movedTTLLabel])
	}
	if got["www"].Spec.TTL != 300 || got["www"].Labels[movedTTLLabel] != "0" {
		t.Errorf("www, which had the zone's TTL: ttl %d, kept %q", got["www"].Spec.TTL, got["www"].Labels[movedTTLLabel])
	}
	if again, err := recs.LowerTTLs(ctx, e.Store, a.ID, 300); err != nil || len(again) != 0 {
		t.Errorf("lowering twice: %+v, %v", again, err)
	}

	from := []netip.Addr{mustAddr("203.0.113.10"), mustAddr("2001:db8::10"), mustAddr("10.0.0.10")}
	// The new server has a public IPv4 address and a private one, and no
	// public IPv6 address.
	to := []netip.Addr{mustAddr("198.51.100.20"), mustAddr("10.0.0.20"), mustAddr("fd00::20")}
	changes, err = recs.Repoint(ctx, e.Store, a.ID, from, to)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Repoint", Changes: changes})
	got = byName()
	if got["@"].Spec.Value != "198.51.100.20" || got["@"].Spec.TTL != 3600 || got["@"].Labels[movedTTLLabel] != "" {
		t.Errorf("the apex: %+v %v", got["@"].Spec, got["@"].Labels)
	}
	if got["intranet"].Spec.Value != "10.0.0.20" {
		t.Errorf("the private record points at %s, want the new server's private address", got["intranet"].Spec.Value)
	}
	// No public IPv6 address to go to: the record stays, with its TTL back.
	if got["www"].Spec.Value != "2001:db8::10" || got["www"].Spec.TTL != 0 {
		t.Errorf("www: %+v", got["www"].Spec)
	}
	if got["elsewhere"].Spec.Value != "198.51.100.99" || got["elsewhere"].Spec.TTL != 7200 {
		t.Errorf("a record of another server changed: %+v", got["elsewhere"].Spec)
	}
}

// TestLoweredRecordsGoShorterStill lowers records lowered already further
// when asked for less, as a move that wants them shorter does while a
// standby pair keeps them short, and gives back the TTLs they had first.
func TestLoweredRecordsGoShorterStill(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	a := e.Account(t)
	zc := zoneChange(t, a, ZoneSpec{Name: "shop.test"})
	e.MustApply(t, changeset.Request{Title: "Create the zone", Changes: []changeset.Change{
		zc,
		recordChange(t, a, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeA, Value: "203.0.113.10", TTL: 3600}),
		recordChange(t, a, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeA, Value: "203.0.113.10"}),
	}})
	recs := &records{m: m}
	lower := func(ttl uint32) {
		t.Helper()
		changes, err := recs.LowerTTLs(ctx, e.Store, a.ID, ttl)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) > 0 {
			e.MustApply(t, changeset.Request{Title: "Lower", Changes: changes})
		}
	}
	lower(300)
	lower(60)
	// Asking for more again leaves them as short as they are.
	lower(300)
	list, err := zoneRecords(ctx, e.Store, zc.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		want := map[string]string{"@": "3600", "www": "0"}[r.Spec.Name]
		if r.Spec.TTL != 60 || r.Labels[movedTTLLabel] != want {
			t.Errorf("%s: ttl %d, kept %q; want 60, kept %q", r.Spec.Name, r.Spec.TTL, r.Labels[movedTTLLabel], want)
		}
	}
	changes, err := recs.Repoint(ctx, e.Store, a.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Give back", Changes: changes})
	if list, err = zoneRecords(ctx, e.Store, zc.ID); err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		want := map[string]uint32{"@": 3600, "www": 0}[r.Spec.Name]
		if r.Spec.TTL != want || r.Labels[movedTTLLabel] != "" {
			t.Errorf("%s given back: ttl %d, kept %q; want %d", r.Spec.Name, r.Spec.TTL, r.Labels[movedTTLLabel], want)
		}
	}
}

// TestClusterSecondaryFollowsItsServer keeps one secondary per owner on
// the server asked for, and drops it.
func TestClusterSecondaryFollowsItsServer(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	recs := &records{m: m}
	owner := capabilities.Owner{ID: store.NewID("srv"), Kind: "cluster.server", Scope: store.ServerScope()}
	web2 := store.NewID("srv")
	req := capabilities.DNSSecondaryRequest{Owner: owner, Server: web2, Title: "web2", Addresses: []netip.Addr{mustAddr("198.51.100.53")}}
	if _, err := recs.Secondary(ctx, e.Store, capabilities.DNSSecondaryRequest{Owner: owner, Title: "web2"}); err == nil {
		t.Error("a secondary without its server was made")
	}
	changes, err := recs.Secondary(ctx, e.Store, req)
	if err != nil || len(changes) != 1 || changes[0].Op != changeset.OpCreate || changes[0].Server != web2 {
		t.Fatalf("making the secondary: %+v, %v", changes, err)
	}
	if changes[0].Labels[capabilities.OwnerLabel] != string(owner.ID) {
		t.Errorf("the secondary doesn't say whose it is: %v", changes[0].Labels)
	}
	// The secondary runs on the other server, which only the cluster
	// module reaches, so it is stored as the pipeline would store it.
	c := changes[0]
	res := &store.Resource{Meta: store.Meta{ID: c.ID, Kind: c.Kind, Scope: c.Scope, Server: c.Server, Labels: c.Labels}, Spec: c.Spec}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, res) }); err != nil {
		t.Fatal(err)
	}
	if again, err := recs.Secondary(ctx, e.Store, req); err != nil || len(again) != 0 {
		t.Errorf("asking again: %+v, %v", again, err)
	}
	req.Addresses = append(req.Addresses, mustAddr("2001:db8:2::53"))
	changes, err = recs.Secondary(ctx, e.Store, req)
	if err != nil || len(changes) != 1 || changes[0].Op != changeset.OpUpdate || changes[0].ID != c.ID {
		t.Fatalf("new addresses: %+v, %v", changes, err)
	}
	var spec SecondarySpec
	if err := json.Unmarshal(changes[0].Spec, &spec); err != nil || len(spec.Addresses) != 2 || spec.Type != SecondaryCluster {
		t.Fatalf("the secondary's new settings: %+v, %v", spec, err)
	}
	// On another server, the old one goes and a new one comes.
	req.Server = store.NewID("srv")
	changes, err = recs.Secondary(ctx, e.Store, req)
	if err != nil || len(changes) != 2 || changes[0].Op != changeset.OpDelete || changes[1].Op != changeset.OpCreate {
		t.Fatalf("another server: %+v, %v", changes, err)
	}
	drop, err := recs.DropSecondary(ctx, e.Store, owner.ID)
	if err != nil || len(drop) != 1 || drop[0].Op != changeset.OpDelete {
		t.Errorf("dropping: %+v, %v", drop, err)
	}
}

// clusterOf stands in for the cluster module: accounts run on its servers,
// which have the addresses given.
type clusterOf map[store.ID][]netip.Addr

func (clusterOf) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return nil, nil
}

func (clusterOf) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	return nil, errors.New("no agents here")
}

func (clusterOf) Moved(ctx context.Context, resource, server store.ID) error { return nil }

func (c clusterOf) AccountAddresses(ctx context.Context, rd store.Reader, account store.ID) ([]netip.Addr, bool, error) {
	r, err := rd.Get(ctx, account)
	if err != nil || r.Server == "" {
		return nil, false, err
	}
	return c[r.Server], true, nil
}

// A new zone of an account that runs on another server of the cluster
// points at that server, and one of an account on this server at this
// server's addresses.
func TestDefaultRecordsOfAnAccountOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	web2 := store.ID("srv_01k70000000000000000000002")
	m := New()
	e := modulestest.New(t, modulestest.Options{}, network(),
		modulestest.StandIn("cluster", capabilities.Servers.Provide(clusterOf{web2: {netip.MustParseAddr("198.51.100.12")}})), m)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "cluster")
	runQueue(t, e)

	apex := func(scope store.Scope, zone string) string {
		t.Helper()
		zc := zoneChange(t, scope, ZoneSpec{Name: zone})
		e.MustApply(t, changeset.Request{Title: "Create " + zone, Changes: []changeset.Change{zc}})
		list, err := zoneRecords(ctx, e.Store, zc.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list {
			if r.Spec.Name == Apex && r.Spec.Type == TypeA {
				return r.Spec.Value
			}
		}
		t.Fatalf("%s has no address at its apex: %+v", zone, list)
		return ""
	}

	id := store.NewID(account.Kind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: id, Kind: account.Kind.Name(), Scope: store.AccountScope(id), Server: web2},
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: "shop", Name: "Shop"}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if got := apex(store.AccountScope(id), "shop.test"); got != "198.51.100.12" {
		t.Errorf("the zone of an account on web2 points at %s", got)
	}
	if got := apex(e.Account(t), "home.test"); got == "198.51.100.12" {
		t.Errorf("the zone of an account on this server points at web2's %s", got)
	}
}
