package stick

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Reconciler returns the reconciler of core.usb_stick.
func (s *Service) Reconciler() reconcile.Reconciler {
	return reconcile.Typed(Kind, reconciler{s})
}

type reconciler struct{ s *Service }

// Plan has nothing to do: what the stick has to have is kept on it by the
// machine itself, whenever it changes.
func (r reconciler) Plan(ctx context.Context, obj *store.Object[USBStickSpec, USBStickStatus], req reconcile.Request) (reconcile.Plan, error) {
	if !obj.Deleted() && req.Facts.Stick == nil {
		return reconcile.Plan{}, ErrNoStick.New()
	}
	return reconcile.Plan{}, nil
}

func (r reconciler) Apply(ctx context.Context, obj *store.Object[USBStickSpec, USBStickStatus], plan reconcile.Plan, ex reconcile.Executor) (USBStickStatus, error) {
	if obj.Deleted() {
		return obj.Status, nil
	}
	st, err := r.s.look(ctx)
	if err != nil {
		return obj.Status, err
	}
	st.Status = obj.Status.Status
	err = reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.s.opts.Now())
	r.s.announce(ctx, obj.ID, obj.Status, st)
	return st, err
}

func (r reconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != "use_pool" {
		return reconcile.ActionPlan{}, errNoAction
	}
	var in UsePoolInput
	if err := json.Unmarshal(req.Input, &in); err != nil {
		return reconcile.ActionPlan{}, err
	}
	pools, err := r.s.pools(ctx, req.Read, req.Facts)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	i := slices.IndexFunc(pools, func(p capabilities.ServerDataPool) bool { return p.ID == in.Pool })
	if i < 0 {
		return reconcile.ActionPlan{}, ErrNoPool.New()
	}
	pool := pools[i]
	switch {
	case pool.Name == req.Facts.DataPool():
		return reconcile.ActionPlan{}, ErrSamePool.New("pool", pool.Name)
	case pool.Refused != nil:
		return reconcile.ActionPlan{}, pool.Refused
	}
	step := agent.MoveServerData.Titled("Move the server's own data to "+pool.Name+" and restart", agent.ServerDataInput{Pool: pool.Name, Mount: pool.Place})
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{step}}}, nil
}
