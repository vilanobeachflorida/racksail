package stick

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/updates"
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
	st = st.over(obj.Status)
	err = reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.s.opts.Now())
	r.s.announce(ctx, obj.ID, obj.Status, st)
	return st, err
}

func (r reconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Facts.Stick == nil {
		return reconcile.ActionPlan{}, ErrNoStick.New()
	}
	switch req.Action {
	case "use_pool":
		return r.planUsePool(ctx, req)
	case "check_image":
		return reconcile.ActionPlan{}, nil
	case "install_image":
		return r.planInstallImage(ctx, req)
	case "go_back":
		st, err := statusOf(req)
		switch {
		case err != nil:
			return reconcile.ActionPlan{}, err
		case st.Data != DataPool:
			return reconcile.ActionPlan{}, ErrNotKept.New()
		case st.Previous == "":
			return reconcile.ActionPlan{}, ErrNoOther.New()
		case !st.Present:
			return reconcile.ActionPlan{}, ErrAway.New()
		}
		step := agent.GoBackToImage.Titled("Start the image "+st.Previous+" again and restart", agent.Empty{})
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{step}}}, nil
	case "keep_image":
		st, err := statusOf(req)
		switch {
		case err != nil:
			return reconcile.ActionPlan{}, err
		case !st.Chosen:
			return reconcile.ActionPlan{}, ErrNotPicked.New("image", st.Image)
		case !st.Present:
			return reconcile.ActionPlan{}, ErrAway.New()
		}
		step := agent.StayOnImage.Titled("Start the image "+st.Image+" from now on", agent.Empty{})
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{step}}}, nil
	}
	return reconcile.ActionPlan{}, errNoAction
}

func statusOf(req reconcile.ActionRequest) (USBStickStatus, error) {
	var st USBStickStatus
	if len(req.Resource.Status) == 0 {
		return st, nil
	}
	return st, json.Unmarshal(req.Resource.Status, &st)
}

func (r reconciler) planUsePool(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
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

// wantedImage is the image an install_image asks for, as the last look
// found it.
func wantedImage(req reconcile.ActionRequest) (updates.SystemImage, UseImageInput, error) {
	var in UseImageInput
	if len(req.Input) > 0 {
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return updates.SystemImage{}, in, err
		}
	}
	st, err := statusOf(req)
	switch {
	case err != nil:
		return updates.SystemImage{}, in, err
	case st.Data != DataPool:
		return updates.SystemImage{}, in, ErrNotKept.New()
	case st.Trial:
		return updates.SystemImage{}, in, ErrTrial.New("image", st.Image)
	case st.Available == nil:
		return updates.SystemImage{}, in, updates.ErrNothingToInstall.New()
	case in.Version != "" && in.Version != st.Available.Version:
		return updates.SystemImage{}, in, updates.ErrStaleCheck.New("found", st.Available.Version, "version", in.Version)
	case !st.Present:
		return updates.SystemImage{}, in, ErrAway.New()
	}
	return *st.Available, in, nil
}

func (r reconciler) planInstallImage(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	image, in, err := wantedImage(req)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	effects, err := r.s.opts.Images.PlanImage(ctx, image, in.KeepRacksail)
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: effects}}, err
}

// ApplyAction looks for images and puts them on the stick, and has the
// panel see what else was done to it.
func (r reconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	switch req.Action {
	case "check_image":
		return r.s.CheckImage(ctx)
	case "install_image":
		image, in, err := wantedImage(req)
		if err != nil {
			return nil, err
		}
		if err := r.s.opts.Images.InstallImage(ctx, image, in.KeepRacksail, agent.CallOptions{Owner: req.Resource.ID}); err != nil {
			return nil, err
		}
		if err := r.s.Refresh(ctx); err != nil {
			return nil, err
		}
		obj, err := r.s.get(ctx)
		if err != nil || obj == nil {
			return nil, err
		}
		return NextImage{Image: obj.Status.Next}, nil
	case "keep_image":
		return nil, r.s.Refresh(ctx)
	}
	return nil, nil
}
