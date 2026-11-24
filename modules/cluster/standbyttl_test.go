package cluster

import (
	"maps"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A pair that fails over by DNS keeps the records of its accounts short:
// the watch looks every so often, and a failover or a failback, which
// gives the records back their TTLs as it points them elsewhere, keeps them
// short again at once. Removing the pair gives them back, but not those of
// an account whose move keeps them short; a pair that fails over by
// floating IP leaves them be.
func TestDNSPairKeepsTTLsShort(t *testing.T) {
	ctx := t.Context()
	dns := &movingDNS{DNS: capabilitiestest.NewDNS("example.com")}
	e, m, web2, _ := clusterOfTwoWith(t, nil, []capabilities.Provision{capabilities.DNS.Provide(dns)})
	one, _ := accountWithPage(t, e, "# one\n")
	two, _ := accountWithPage(t, e, "# two\n")
	id := pairOf(t, e, m, web2, FailoverSpec{})
	both := map[store.ID]uint32{one.ID: standbyTTL, two.ID: standbyTTL}

	m.watchStandbys(ctx)
	if got := dns.short(); !maps.Equal(got, both) {
		t.Fatalf("the watch kept %v short, want %v", got, both)
	}
	m.watchStandbys(ctx)
	if got := dns.short(); len(got) > 0 {
		t.Errorf("the watch looked again at once: %v", got)
	}

	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := dns.short(); !maps.Equal(got, both) {
		t.Errorf("failing over kept %v short, want %v", got, both)
	}
	// Failed over, the accounts the standby runs are still the pair's.
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	m.keepTTLsShort(ctx, pair, time.Now().UTC().Add(ttlsEvery))
	if got := dns.short(); !maps.Equal(got, both) {
		t.Errorf("the watch kept %v short while the standby serves, want %v", got, both)
	}
	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := dns.short(); !maps.Equal(got, both) {
		t.Errorf("failing back kept %v short, want %v", got, both)
	}

	// two is moving, and its move keeps its records short.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID(Move.Info().Prefix), Kind: Move.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, MoveSpec{Account: two.ID, To: web2}), Status: modulestest.JSON(t, MoveStatus{Stage: StageCopying, Lowered: true})})
	}); err != nil {
		t.Fatal(err)
	}
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	before := len(dns.moves())
	e.MustApply(t, changeset.Request{Title: "Remove the pair", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Standby.Name(), ID: id, Revision: pair.Revision,
	}}})
	e.Settle(t)
	given := dns.moves()[before:]
	if len(given) != 1 || given[0].account != one.ID || given[0].from != nil || given[0].to != nil {
		t.Errorf("removing the pair pointed %+v, want only the TTLs of %s given back", given, one.ID)
	}

	// A pair that fails over by floating IP leaves the records be.
	floating := &store.Object[StandbySpec, StandbyStatus]{
		Meta:   store.Meta{ID: store.NewID(Standby.Info().Prefix), Kind: Standby.Name(), Scope: store.ServerScope()},
		Spec:   StandbySpec{Name: "floating", Standby: web2, Failover: FailoverSpec{Method: FailoverFloatingIP}},
		Status: StandbyStatus{State: StateStandingBy},
	}
	m.keepTTLsShort(ctx, floating, time.Now().UTC())
	if got := dns.short(); len(got) > 0 {
		t.Errorf("a pair that fails over by floating IP kept %v short", got)
	}
}
