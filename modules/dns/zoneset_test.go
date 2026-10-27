package dns

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// countingReader counts the lists of each kind made through it.
type countingReader struct {
	store.Reader
	lists map[string]int
}

func (c *countingReader) List(ctx context.Context, q store.Query) (*store.Page, error) {
	c.lists[q.Kind]++
	return c.Reader.List(ctx, q)
}

// Publishing every zone, as changes to the settings, the name servers and
// the secondaries do, reads the zones, secondaries and name servers once
// for all of them, and each zone's own records once.
func TestPublishingEveryZoneReadsTheOthersOnce(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	var created []*store.Resource
	add := func(kind string, spec any) store.ID {
		r := &store.Resource{Meta: store.Meta{ID: store.NewID(map[string]string{Zone.Name(): "zone", Record.Name(): "rec"}[kind]), Kind: kind, Scope: scope}, Spec: modulestest.JSON(t, spec)}
		created = append(created, r)
		return r.ID
	}
	parent := add(Zone.Name(), ZoneSpec{Name: "example.com", Mode: ModePrimary})
	add(Record.Name(), RecordSpec{Zone: parent, Name: "www", Type: TypeA, Value: "203.0.113.30"})
	// The zone between keeps example.com from delegating to the one below it.
	add(Zone.Name(), ZoneSpec{Name: "shop.example.com", Mode: ModePrimary})
	add(Zone.Name(), ZoneSpec{Name: "eu.shop.example.com", Mode: ModePrimary})
	const children = 30
	for i := range children {
		add(Zone.Name(), ZoneSpec{Name: fmt.Sprintf("c%d.example.com", i), Mode: ModePrimary})
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for _, r := range created {
			if err := tx.Create(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	env, err := m.environment(ctx, e.Store, system.MachineFacts{Hostname: "server.example.net"})
	if err != nil {
		t.Fatal(err)
	}
	cr := &countingReader{Reader: e.Store, lists: map[string]int{}}
	p, err := m.publishAll(ctx, cr, "", env)
	if err != nil {
		t.Fatal(err)
	}
	zones := children + 3
	if len(p.built) != zones || len(p.steps) != zones {
		t.Fatalf("published %d zones in %d steps, want %d", len(p.built), len(p.steps), zones)
	}
	if cr.lists[Zone.Name()] != 1 || cr.lists[Secondary.Name()] != 1 || cr.lists[Nameservers.Name()] > 2 || cr.lists[Record.Name()] != zones {
		t.Errorf("publishing %d zones listed %v", zones, cr.lists)
	}

	// Each file is the one the zone alone is built as.
	for _, b := range p.built {
		alone, err := m.buildZone(ctx, e.Store, getZone(t, e, b.zone), env)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := string(b.file.Render()), string(alone.file.Render()); got != want {
			t.Errorf("%s published with every zone:\n%s\nalone:\n%s", b.file.Name, got, want)
		}
		if b.file.Name != "example.com" {
			continue
		}
		file := string(b.file.Render())
		for i := range children {
			if want := fmt.Sprintf("c%d\t3600\tIN\tNS\tns1.example.net.", i); !strings.Contains(file, want) {
				t.Errorf("example.com doesn't delegate c%d:\n%s", i, file)
			}
		}
		if !strings.Contains(file, "shop\t3600\tIN\tNS") || strings.Contains(file, "eu.shop\t") {
			t.Errorf("example.com delegates past shop.example.com:\n%s", file)
		}
	}
}

// Zones on other servers are published again for a change being carried
// out, not at every resync of the name servers, secondaries or settings.
func TestWhatReachesZonesOnOtherServers(t *testing.T) {
	ready := store.Status{Phase: store.PhaseReady, ObservedGeneration: 3}
	for _, c := range []struct {
		what       string
		st         store.Status
		generation int64
		deleted    bool
		want       bool
	}{
		{"the resync", ready, 3, false, false},
		{"a new generation", ready, 4, false, true},
		{"a delete", ready, 3, true, true},
		{"a retry of a failed apply", store.Status{Phase: store.PhaseFailed, ObservedGeneration: 3}, 3, false, true},
		{"the first reconcile", store.Status{}, 1, false, true},
	} {
		if got := changing(c.st, c.generation, c.deleted); got != c.want {
			t.Errorf("%s: changing is %v", c.what, got)
		}
	}
}
