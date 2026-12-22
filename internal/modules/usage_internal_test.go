package modules

import (
	"context"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What was written before the manager began to watch for writes is
// counted once it does, as a resource a job picked up again at start
// creates, or one the panel stopped too soon after to count.
func TestRunCountsWhatCameBeforeTheWatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	kinds := store.NewKindRegistry()
	if err := kinds.Register(Kind); err != nil {
		t.Fatal(err)
	}
	site := store.Define[siteSpec, store.Status](store.KindInfo{Name: "web.site", Prefix: "site", Scope: store.ScopeServer, Title: "Site", Plural: "sites", Description: "A site."})
	reg := NewRegistry()
	if err := reg.Add(withKinds{NewBase(manifestYAML("web", "dependencies: {}\n")), []store.Kind{site}}, kinds); err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory(kinds)
	module := Kind.New(store.ServerScope(), ModuleSpec{Module: "web", Enabled: true})
	module.ID = store.NewID(Kind.Info().Prefix)
	page := site.New(store.ServerScope(), siteSpec{})
	page.ID = store.NewID(site.Info().Prefix)
	err := st.Write(ctx, store.WriteMeta{Actor: "test"}, func(tx store.Tx) error {
		for _, r := range []func() (*store.Resource, error){
			func() (*store.Resource, error) { return Kind.Encode(module) },
			func() (*store.Resource, error) { return site.Encode(page) },
		} {
			res, err := r()
			if err != nil {
				return err
			}
			if err := tx.Create(ctx, res); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetStatus(ctx, st, module.ID, ModuleStatus{State: StateOn}); err != nil {
		t.Fatal(err)
	}
	m := NewManager(reg, ManagerOptions{Services: &Services{Store: st, Kinds: kinds}})
	if err := m.Load(ctx); err != nil {
		t.Fatal(err)
	}
	go m.Run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for m.State("web") != StateActive {
		if time.Now().After(deadline) {
			t.Fatalf("web is %s with a site it didn't count, not active", m.State("web"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	obj, err := Kind.Get(ctx, st, module.ID)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.State != StateActive || obj.Status.Usage.Resources != 1 {
		t.Errorf("the status says %s, used by %d", obj.Status.State, obj.Status.Usage.Resources)
	}
}
