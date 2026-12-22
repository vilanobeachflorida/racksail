package storage

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// One problem with a pool is one item in the attention inbox, however many
// ways Racksail heard of it: the module's own item says it, not the pool's
// item as a resource, the event that said the pool is degraded or the
// drift the agent reported when one of the pool's units failed. Once the
// pool is healthy again nothing is left of it, the events alone included.
func TestADegradedPoolIsOneItem(t *testing.T) {
	ctx := context.Background()
	m := New()
	e := modulestest.New(t, modulestest.Options{Machine: fastMachine()}, m)
	e.TurnOn(t, "storage")
	addDisks(t, e.Machine, hdd("sdc", "M0003", 4))
	pool := createPool(t, PoolSpec{Name: "mirror", Type: TypeMD, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Mirror", Changes: []changeset.Change{pool}})
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, pool.ID)
	if p := getPool(t, e, pool.ID); p.Status.Health != HealthDegraded || p.Status.Phase != store.PhaseDegraded {
		t.Fatalf("without a disk: %+v", p.Status)
	}
	// The agent reports that a unit of the pool's failed. The reconcile the
	// report queues, which the tests run themselves, finds nothing to put
	// back, as the pool's own status says what went wrong.
	if err := e.Runner.ReportDrift(ctx, reconcile.DriftReport{Resource: pool.ID, Changes: []string{"racksail-mdadm-mirror.service failed"}}); err != nil {
		t.Fatal(err)
	}
	if p := getPool(t, e, pool.ID); !p.Status.IsTrue(reconcile.ConditionDrifted) {
		t.Fatalf("the reported drift isn't marked: %+v", p.Status.Conditions)
	}
	resync(t, e, pool.ID)
	if p := getPool(t, e, pool.ID); p.Status.IsTrue(reconcile.ConditionDrifted) || p.Status.Phase != store.PhaseDegraded {
		t.Fatalf("after the reconcile the report queued: %+v", p.Status)
	}

	alerts := inbox.Registration{Name: "alerts", Source: inbox.Alerts{Events: e.Events, Types: m.Events, Store: e.Store}}
	resources := inbox.Registration{Name: "resources", Source: inbox.Resources{Store: e.Store, Kinds: e.Kinds}}
	about := func(sources ...inbox.Registration) []string {
		t.Helper()
		res, err := inbox.New(ctx, inbox.Options{Sources: sources}).List(ctx, inbox.Query{All: true}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range res.Items {
			if it.Subject == pool.ID {
				out = append(out, it.ID)
			}
		}
		return out
	}
	all := append([]inbox.Registration{resources, alerts}, m.InboxSources(e.Services)...)
	if got, want := about(all...), []string{"storage-pool-" + string(pool.ID) + "-health"}; !slices.Equal(got, want) {
		t.Errorf("a degraded pool = %v, want %v", got, want)
	}
	// Without the module's items, the pool's own and the event say it.
	if got := about(resources, alerts); len(got) != 2 {
		t.Errorf("a degraded pool without the module's items = %v", got)
	}

	cs := e.MustApply(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{action(pool.ID, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0003", Confirm: "M0003"})}})
	var out ReplaceOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("output %s: %v", cs.Changes[0].Output, err)
	}
	if job := waitJob(t, e, out.Job); job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	resync(t, e, pool.ID)
	if p := getPool(t, e, pool.ID); p.Status.Health != HealthHealthy || len(eventsOf(t, e, EventPoolHealthy)) != 1 {
		t.Fatalf("after the rebuild: %+v", p.Status)
	}
	if got := about(all...); len(got) != 0 {
		t.Errorf("a pool that is healthy again = %v", got)
	}
	if got := about(alerts); len(got) != 0 {
		t.Errorf("the events of a pool that is healthy again = %v", got)
	}
}
