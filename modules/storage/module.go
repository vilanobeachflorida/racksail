package storage

import (
	"context"
	_ "embed"
	"encoding/json"
	"slices"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the storage module.
type Module struct {
	modules.Base
	// svc are the panel's services, there while the module is on; its
	// reconcilers, jobs and capabilities reach the agent, events and jobs
	// through them.
	svc atomic.Pointer[modules.Services]
	// handled are the job queues the module's jobs are registered on.
	handled handledJobs
}

func init() {
	modules.Register(New())
}

// New returns the storage module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest)}
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return []store.Kind{Disk, Pool, Volume, Settings} }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(Disk, &diskReconciler{m: m}),
		reconcile.Typed(Pool, &poolReconciler{m: m}),
		reconcile.Typed(Volume, &volumeReconciler{m: m}),
		reconcile.Typed(Settings, &settingsReconciler{m: m}),
	}
}

// Start implements modules.Starter: it keeps the services the module's
// reconcilers, jobs and capabilities use.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.svc.Store(svc)
	return m.handleJobs(svc)
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error { return nil }

// services returns the panel's services, or nil before the module started.
func (m *Module) services() *modules.Services { return m.svc.Load() }

// bind keeps the services for work that runs before Start, as the
// capabilities and hooks the panel builds when it starts.
func (m *Module) bind(svc *modules.Services) {
	if svc != nil && m.svc.Load() == nil {
		m.svc.Store(svc)
	}
}

// install returns the steps that install one of the module's software the
// first time a resource needs it.
func (m *Module) install(ctx context.Context, rd store.Reader, upstream string) ([]agent.Step, error) {
	return modules.InstallSteps(ctx, rd, m.Manifest(), upstream, modules.Install{})
}

// enqueue asks for a resource to be reconciled again, as after an action
// whose result its status shows.
func (m *Module) enqueue(id store.ID, reason string) {
	if svc := m.services(); svc != nil && svc.Modules != nil {
		svc.Modules.Enqueue(id, reason)
	}
}

// lookAgain asks for a resource to be looked at once wait has passed, rather
// than when the resync comes round to it.
func (m *Module) lookAgain(id store.ID, wait time.Duration) {
	if svc := m.services(); svc != nil && svc.Modules != nil {
		svc.Modules.LookAgain(id, wait)
	}
}

// settings returns the storage settings, or the defaults while nobody saved
// any.
func settings(ctx context.Context, rd store.Reader) (SettingsSpec, error) {
	objs, _, err := Settings.List(ctx, rd, store.Query{Limit: 1})
	if err != nil {
		return SettingsSpec{}, err
	}
	if len(objs) == 0 || objs[0].Deleted() {
		return defaultSettingsSpec, nil
	}
	return withSettingDefaults(objs[0].Spec), nil
}

// output decodes the output of the last step of an operation.
func output[T any](results []agent.StepResult, op string) (T, bool) {
	var out T
	for i := len(results) - 1; i >= 0; i-- {
		if results[i].Step.Op != op || len(results[i].Output) == 0 {
			continue
		}
		if err := json.Unmarshal(results[i].Output, &out); err != nil {
			return out, false
		}
		return out, true
	}
	return out, false
}

// listAll lists every resource of a kind that isn't being deleted.
func listAll[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], q store.Query) ([]*store.Object[S, T], error) {
	var out []*store.Object[S, T]
	q.Limit = store.MaxLimit
	for {
		page, next, err := kind.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, o := range page {
			if !o.Deleted() {
				out = append(out, o)
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// poolOfDisk finds the pool a disk is in.
func poolOfDisk(ctx context.Context, rd store.Reader, serial string) (*store.Object[PoolSpec, PoolStatus], error) {
	pools, err := listAll(ctx, rd, Pool, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, p := range pools {
		if slices.ContainsFunc(p.Spec.Disks, func(d PoolDisk) bool { return d.Serial == serial }) {
			return p, nil
		}
	}
	return nil, nil
}
